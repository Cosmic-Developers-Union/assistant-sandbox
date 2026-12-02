package hostroot

import (
	"archive/tar"
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/filesystem/qcowfs"
	"github.com/klauspost/compress/zstd"
)

//go:embed uml-kernel-amd64.zst
var umlKernel []byte

//go:embed uml-loader-amd64.zst
var umlLoader []byte

//go:embed uml-libc-amd64.zst
var umlLibc []byte

//go:embed uml-alpine-amd64.qcow2.zst
var umlAlpine []byte

//go:embed uml-debian-amd64.qcow2.zst
var umlDebian []byte

//go:embed uml-system-amd64.qcow2.zst
var umlSystem []byte

//go:embed uml-data-amd64.qcow2.zst
var umlData []byte

//go:embed uml-apt-relay-amd64.zst
var umlRelay []byte

func UMLRoot(debian bool) (*qcowfs.Image, error) {
	if debian {
		return openUMLImage(umlDebian)
	}
	return openUMLImage(umlAlpine)
}

func UMLSystemTemplate() (*qcowfs.Image, error) { return openUMLImage(umlSystem) }

func UMLDataTemplate() (*qcowfs.Image, error) { return openUMLImage(umlData) }

func openUMLImage(asset []byte) (*qcowfs.Image, error) {
	decoder, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(768<<20))
	if err != nil {
		return nil, err
	}
	defer decoder.Close()
	data, err := decoder.DecodeAll(asset, nil)
	if err != nil {
		return nil, err
	}
	return qcowfs.OpenImage(bytes.NewReader(data), int64(len(data)))
}

// WriteUMLKernel writes the kernel and selects the adjacent bundled loader.
func WriteUMLKernel(destination io.Writer) error {
	decoder, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return err
	}
	defer decoder.Close()
	kernel, err := decoder.DecodeAll(umlKernel, nil)
	if err != nil {
		return err
	}
	interpreter := []byte("/lib64/ld-linux-x86-64.so.2\x00")
	if bytes.Count(kernel, interpreter) != 1 {
		return errors.New("invalid UML ELF interpreter")
	}
	offset := bytes.Index(kernel, interpreter)
	clear(kernel[offset : offset+len(interpreter)])
	copy(kernel[offset:], "./assistant-ld.so")
	_, err = destination.Write(kernel)
	return err
}

// WriteUMLRuntime writes the loader and libc for the host-side UML process.
func WriteUMLRuntime(loader, libc io.Writer) error {
	for _, file := range []struct {
		writer io.Writer
		data   []byte
	}{{loader, umlLoader}, {libc, umlLibc}} {
		reader, err := zstd.NewReader(bytes.NewReader(file.data), zstd.WithDecoderConcurrency(1))
		if err != nil {
			return err
		}
		_, err = io.Copy(file.writer, reader)
		reader.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// WriteUMLInitramfs writes the early boot environment and session script.
func WriteUMLInitramfs(ctx context.Context, destination io.Writer, session string, debian, layered bool, systemFilesystem string, imported []byte) error {
	image := &newcArchive{destination: destination}
	for _, dir := range []string{"bin", "dev", "lib", "root", "lower", "state"} {
		if err := image.add(dir, 0o040755, 0, 0, 0, nil); err != nil {
			return err
		}
	}
	tools := map[string]bool{"bin/busybox": true, "lib/ld-musl-x86_64.so.1": true}
	foundTools := errors.New("found UML boot tools")
	err := walkArchive(ctx, Archive(), func(name string, header *tar.Header, data io.Reader) error {
		if !tools[name] {
			return nil
		}
		if err := image.add(name, 0o100755, header.Size, 0, 0, data); err != nil {
			return err
		}
		delete(tools, name)
		if len(tools) == 0 {
			return foundTools
		}
		return nil
	})
	if !errors.Is(err, foundTools) {
		return errors.Join(errors.New("incomplete UML bootstrap"), err)
	}
	const linker = "ld-musl-x86_64.so.1"
	if err := image.add("lib/libc.musl-x86_64.so.1", 0o120777, int64(len(linker)), 0, 0, strings.NewReader(linker)); err != nil {
		return err
	}
	if err := image.add("dev/ubda", 0o060600, 0, 98, 0, nil); err != nil {
		return err
	}
	if err := image.add("dev/ubdb", 0o060600, 0, 98, 16, nil); err != nil {
		return err
	}
	for _, device := range []struct {
		name         string
		major, minor uint32
	}{
		{"console", 5, 1}, {"tty", 5, 0}, {"tty1", 4, 1}, {"tty2", 4, 2}, {"tty3", 4, 3},
		{"null", 1, 3}, {"zero", 1, 5}, {"full", 1, 7}, {"random", 1, 8}, {"urandom", 1, 9},
	} {
		if err := image.add("dev/"+device.name, 0o020666, 0, device.major, device.minor, nil); err != nil {
			return err
		}
	}
	if debian {
		decoder, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
		if err != nil {
			return err
		}
		data, err := decoder.DecodeAll(umlRelay, nil)
		decoder.Close()
		if err != nil {
			return err
		}
		if err := image.add("assistant-apt", 0o100755, int64(len(data)), 0, 0, bytes.NewReader(data)); err != nil {
			return err
		}
	}
	if len(imported) > 0 {
		if err := image.add("assistant-import.tar", 0o100600, int64(len(imported)), 0, 0, bytes.NewReader(imported)); err != nil {
			return err
		}
	}
	const start = `#!/bin/busybox sh
set -e
`
	mount := "/bin/busybox mount -t ext4 /dev/ubda /root\n"
	if layered {
		mount = "/bin/busybox mount -t ext4 -o ro,noload /dev/ubda /lower\n"
		if systemFilesystem == "btrfs" {
			mount += `/bin/busybox mount -t btrfs -o subvolid=5 /dev/ubdb /state
/bin/busybox mkdir -p /state/assistant-system/upper /state/assistant-system/work
/bin/busybox mount -t overlay -o lowerdir=/lower,upperdir=/state/assistant-system/upper,workdir=/state/assistant-system/work overlay /root
`
		} else {
			mount += `/bin/busybox mount -t ext4 /dev/ubdb /state
/bin/busybox mount -t overlay -o lowerdir=/lower,upperdir=/state/upper,workdir=/state/work overlay /root
`
		}
	}
	const run = `
if [ -f /assistant-import.tar ]; then
    /bin/busybox tar -x -f /assistant-import.tar -C /root
    /bin/busybox sync -f /root
fi
/bin/busybox mkdir -p /root/dev /root/run /root/work /root/proc /root/sys /root/tmp
/bin/busybox mount -t devtmpfs devtmpfs /root/dev
/bin/busybox mount -t tmpfs tmpfs /root/run
/bin/busybox cp /assistant-session /root/run/assistant-session
/bin/busybox cp /bin/busybox /root/run/busybox
/bin/busybox cp /lib/ld-musl-x86_64.so.1 /root/run/ld-musl
if [ -x /assistant-apt ]; then /bin/busybox cp /assistant-apt /root/run/assistant-apt; fi
exec /bin/busybox switch_root /root /bin/sh /run/assistant-session
`
	init := start + mount + run
	if err := image.add("assistant-session", 0o100600, int64(len(session)), 0, 0, strings.NewReader(session)); err != nil {
		return err
	}
	if err := image.add("init", 0o100755, int64(len(init)), 0, 0, strings.NewReader(init)); err != nil {
		return err
	}
	return image.add("TRAILER!!!", 0, 0, 0, 0, nil)
}

type newcArchive struct {
	destination io.Writer
	inode       uint32
}

func (archive *newcArchive) add(name string, mode uint32, size int64, major, minor uint32, data io.Reader) error {
	archive.inode++
	nameSize := len(name) + 1
	if _, err := fmt.Fprintf(archive.destination, "070701%08x%08x00000000000000000000000100000000%08x0000000000000000%08x%08x%08x00000000%s\x00",
		archive.inode, mode, size, major, minor, nameSize, name); err != nil {
		return err
	}
	var zero [3]byte
	if _, err := archive.destination.Write(zero[:-(110+nameSize)&3]); err != nil {
		return err
	}
	if size == 0 {
		return nil
	}
	if _, err := io.CopyN(archive.destination, data, size); err != nil {
		return err
	}
	_, err := archive.destination.Write(zero[:-size&3])
	return err
}
