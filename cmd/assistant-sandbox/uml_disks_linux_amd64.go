package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/filesystem/qcowfs"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/guest/hostroot"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/platform/filesystem"
	"golang.org/x/sys/unix"
)

type umlBlockStorage interface {
	io.ReaderAt
	io.WriterAt
	Size() int64
	Flush() error
}

type umlDiskDevice struct {
	image      umlBlockStorage
	target     string
	filesystem string
	readOnly   bool
}

type umlDisks struct {
	devices          []umlDiskDevice
	resources        []io.Closer
	layered          bool
	systemFilesystem string
	imported         []byte
	migration        *filesystem.QCOWMigration
}

func (disks *umlDisks) close() {
	for i := len(disks.resources) - 1; i >= 0; i-- {
		_ = disks.resources[i].Close()
	}
}

func openUMLDisks(ctx context.Context, system *filesystem.QCOWDisk, mounts []diskMount, memory uint64) (_ *umlDisks, err error) {
	// UML provides sixteen devices. Reserve two for the system.
	if len(mounts) > 14 {
		return nil, errors.New("--disk supports at most fourteen independent mounts")
	}
	disks := &umlDisks{layered: true, systemFilesystem: "ext4"}
	defer func() {
		if err != nil {
			disks.close()
		}
	}()

	state, err := disks.openSystem(ctx, system, memory)
	if err != nil {
		return nil, err
	}
	if disks.layered {
		core, err := hostroot.UMLRoot(system != nil)
		if err != nil {
			return nil, err
		}
		disks.devices = append(disks.devices, umlDiskDevice{image: core, readOnly: true})
	}
	disks.devices = append(disks.devices, umlDiskDevice{image: state})
	for _, mount := range mounts {
		disk, err := filesystem.OpenQCOWDisk(mount.image)
		if err != nil {
			return nil, fmt.Errorf("disk at %s: %w", mount.target, err)
		}
		disks.resources = append(disks.resources, disk)
		image, err := disks.openWritable(ctx, disk, hostroot.UMLDataTemplate)
		if err != nil {
			return nil, fmt.Errorf("disk at %s: %w", mount.target, err)
		}
		fstype, _, err := umlDiskFilesystem(image)
		if err != nil {
			return nil, fmt.Errorf("disk at %s: %w", mount.target, err)
		}
		disks.devices = append(disks.devices, umlDiskDevice{image: image, target: mount.target, filesystem: fstype})
	}
	return disks, nil
}

func (disks *umlDisks) openSystem(ctx context.Context, disk *filesystem.QCOWDisk, memory uint64) (umlBlockStorage, error) {
	if disk == nil {
		template, err := hostroot.UMLSystemTemplate()
		if err != nil {
			return nil, err
		}
		return qcowfs.NewLayer(template, int64(memory/4)) //nolint:gosec // The CLI caps guest memory at 16 GiB.
	}
	image, source, err := disk.Image()
	if err == nil {
		portable, err := filesystem.IsPortableSnapshot(image)
		if err == nil && portable {
			disks.resources = append(disks.resources, source)
			return disks.stageMigration(ctx, disk, source)
		}
		if err := errors.Join(err, source.Close()); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	writable, err := disks.openWritable(ctx, disk, hostroot.UMLSystemTemplate)
	if err != nil {
		return nil, err
	}
	fstype, label, err := umlDiskFilesystem(writable)
	if err != nil {
		return nil, err
	}
	disks.systemFilesystem = fstype
	// Earlier amd64 releases stored a complete root inside the image.
	disks.layered = fstype == "btrfs" || label == "assistant-upper"
	if label == "assistant-data" {
		return nil, errors.New("attach a data disk with --disk /mountpoint=image.qcow2")
	}
	return writable, nil
}

func (disks *umlDisks) stageMigration(ctx context.Context, disk *filesystem.QCOWDisk, source *os.File) (*qcowfs.Image, error) {
	if err := leaseUMLImage(source); err != nil {
		return nil, err
	}
	imported, err := umlImportPortable(ctx, disk)
	if err != nil {
		return nil, err
	}
	template, err := hostroot.UMLSystemTemplate()
	if err != nil {
		return nil, err
	}
	migration, err := disk.StageMigration(ctx, source, template)
	if err != nil {
		return nil, err
	}
	disks.resources = append(disks.resources, migration)
	if err := leaseUMLImage(migration.File); err != nil {
		return nil, err
	}
	disks.imported, disks.migration = imported, migration
	return migration.Image, nil
}

func (disks *umlDisks) openWritable(ctx context.Context, disk *filesystem.QCOWDisk, template func() (*qcowfs.Image, error)) (*qcowfs.Image, error) {
	file, err := disk.WritableFile()
	if errors.Is(err, os.ErrNotExist) {
		image, err := template()
		if err != nil {
			return nil, err
		}
		if err := disk.Initialize(ctx, image); err != nil {
			return nil, err
		}
		file, err = disk.WritableFile()
		if err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	disks.resources = append(disks.resources, file)
	if err := leaseUMLImage(file); err != nil {
		return nil, err
	}
	return filesystem.ReadWriteQCOW(file)
}

func leaseUMLImage(file *os.File) error {
	// The lease on the pathname coordinates creation. The inode lease also
	// prevents concurrently attaching the same disk through a hard link.
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("lease QCOW2 image: %w", err)
	}
	return nil
}

func umlDiskFilesystem(image io.ReaderAt) (string, string, error) {
	// The primary Btrfs superblock is at 64 KiB. Read through num_devices.
	var superblock [0x90]byte
	_, err := image.ReadAt(superblock[:], 64<<10)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", "", err
	}
	if err == nil && string(superblock[0x40:0x48]) == "_BHRfS_M" {
		if binary.LittleEndian.Uint64(superblock[0x88:]) != 1 {
			return "", "", errors.New("a single-device Btrfs filesystem is required")
		}
		return "btrfs", "", nil
	}

	var ext4 [136]byte
	_, err = image.ReadAt(ext4[:], 1024)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", "", err
	}
	if err == nil && binary.LittleEndian.Uint16(ext4[56:]) == 0xef53 {
		return "ext4", strings.TrimRight(string(ext4[120:136]), "\x00"), nil
	}
	return "", "", errors.New("QCOW2 requires ext4 or Btrfs on the whole virtual disk")
}
