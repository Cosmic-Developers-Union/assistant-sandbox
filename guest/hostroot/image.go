// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package hostroot 提供固定的 linux/amd64 客体根文件系统。
package hostroot

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/klauspost/compress/zstd"
)

const (
	maxArchiveBytes = 2 << 30
	maxFileBytes    = 256 << 20
)

var (
	// ErrInvalidArchive 表示镜像摘要、格式或必需文件不符合固定契约。
	ErrInvalidArchive = errors.New("invalid amd64 root filesystem")
)

var (
	initOnce sync.Once
	initData []byte
	initErr  error
)

func loadInitBinary() ([]byte, error) {
	reader, err := openArchive(Archive())
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	// The build puts the trusted helper first among files so capability
	// probes can start without decompressing the rest of the image.
	files := tar.NewReader(reader)
	for {
		header, err := files.Next()
		if err != nil {
			return nil, fmt.Errorf("%w: read assistant-init: %w", ErrInvalidArchive, err)
		}
		if header.Typeflag == tar.TypeDir {
			continue
		}
		if cleanArchivePath(header.Name) != "usr/lib/assistant-sandbox/assistant-init" ||
			header.Typeflag != tar.TypeReg || header.Size <= 0 || header.Size > maxFileBytes {
			return nil, fmt.Errorf("%w: first archive file must be assistant-init", ErrInvalidArchive)
		}
		return io.ReadAll(files)
	}
}

func openArchive(archive []byte) (*zstd.Decoder, error) {
	if digest := fmt.Sprintf("%x", sha256.Sum256(archive)); digest != ArchiveSHA256 {
		return nil, fmt.Errorf("%w: sha256=%s want %s", ErrInvalidArchive, digest, ArchiveSHA256)
	}
	reader, err := zstd.NewReader(bytes.NewReader(archive),
		zstd.WithDecoderConcurrency(2), zstd.WithDecoderMaxMemory(maxArchiveBytes))
	if err != nil {
		return nil, fmt.Errorf("%w: zstd: %w", ErrInvalidArchive, err)
	}
	return reader, nil
}

// WriteInit writes the trusted init from the verified embedded archive.
func WriteInit(destination io.Writer) error {
	initOnce.Do(func() {
		initData, initErr = loadInitBinary()
	})
	if initErr != nil {
		return initErr
	}
	_, err := destination.Write(initData)
	return err
}

// Verify 校验固定摘要、Zstandard/tar 完整性和必需运行时路径。
func Verify(archive []byte) error {
	return walkArchive(context.Background(), archive, nil)
}

// Extract 校验镜像并解包到调用方提供的空目录。
func Extract(ctx context.Context, archive []byte, destination string) error {
	return walkArchive(ctx, archive, func(name string, header *tar.Header, files io.Reader) error {
		return extractEntry(destination, name, header, files)
	})
}

func walkArchive(ctx context.Context, archive []byte, visit func(string, *tar.Header, io.Reader) error) error {
	reader, err := openArchive(archive)
	if err != nil {
		return err
	}
	defer reader.Close()
	files := tar.NewReader(reader)
	required := map[string]bool{
		"usr/bin/bash": false, "usr/bin/sh": false,
		"usr/bin/node": false, "usr/bin/python3": false,
		"usr/lib/assistant-sandbox/assistant-init": false, "usr/lib/x86_64-linux-gnu/libc.so.6": false,
		"usr/bin/git": false, "usr/bin/npm": false, "usr/bin/tcc": false,
		"usr/bin/apt": false, "usr/bin/ps": false, "usr/bin/top": false,
		"usr/bin/gcc": false, "usr/bin/g++": false, "usr/bin/make": false,
		"usr/bin/pip3": false, "usr/bin/pkg-config": false, "usr/bin/curl": false,
	}

	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := files.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%w: tar: %w", ErrInvalidArchive, err)
		}
		name := cleanArchivePath(header.Name)
		if header.Size < 0 || header.Size > maxFileBytes || total+header.Size > maxArchiveBytes {
			return fmt.Errorf("%w: size limit at %s", ErrInvalidArchive, name)
		}
		total += header.Size
		if _, ok := required[name]; ok && header.Typeflag != tar.TypeDir {
			required[name] = true
		}
		if visit != nil && name != "." && name != "" {
			if err := visit(name, header, files); err != nil {
				return err
			}
		}
	}
	// Read past the tar end markers to check the compressed frame's checksum.
	if _, err := io.Copy(io.Discard, reader); err != nil {
		return fmt.Errorf("%w: finish zstd frame: %w", ErrInvalidArchive, err)
	}
	for name, found := range required {
		if !found {
			return fmt.Errorf("%w: missing %s", ErrInvalidArchive, name)
		}
	}
	return nil
}

func extractEntry(destination, name string, header *tar.Header, files io.Reader) error {
	target := path.Join(destination, name)
	if err := ensureParents(destination, target); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrInvalidArchive, name, err)
	}
	switch header.Typeflag {
	case tar.TypeDir:
		if err := os.MkdirAll(target, archiveMode(header.Mode)|0o700); err != nil {
			return fmt.Errorf("%w: mkdir %s: %w", ErrInvalidArchive, name, err)
		}
	case tar.TypeReg:
		if err := extractFile(target, files, header.Size, archiveMode(header.Mode)); err != nil {
			return fmt.Errorf("%w: file %s: %w", ErrInvalidArchive, name, err)
		}
	case tar.TypeSymlink:
		if err := os.Symlink(header.Linkname, target); err != nil {
			return fmt.Errorf("%w: symlink %s: %w", ErrInvalidArchive, name, err)
		}
	case tar.TypeLink:
		source := path.Join(destination, cleanArchivePath(header.Linkname))
		if !withinRoot(destination, source) {
			return fmt.Errorf("%w: hardlink escapes root: %s", ErrInvalidArchive, header.Linkname)
		}
		if err := os.Link(source, target); err != nil {
			return fmt.Errorf("%w: hardlink %s: %w", ErrInvalidArchive, name, err)
		}
	}
	return nil
}

func archiveMode(mode int64) fs.FileMode {
	return fs.FileMode(uint32(mode) & 0o7777) //nolint:gosec // tar permission bits are explicitly masked
}

func cleanArchivePath(name string) string {
	name = strings.TrimPrefix(path.Clean(strings.TrimPrefix(name, "./")), "/")
	if name == ".." || strings.HasPrefix(name, "../") {
		return ""
	}
	return name
}

func withinRoot(root, target string) bool {
	relative, err := filepath.Rel(root, target)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, "../")
}

func ensureParents(root, target string) error {
	for parent := path.Dir(target); parent != root && parent != "."; parent = path.Dir(parent) {
		info, err := os.Lstat(parent)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("parent %s is not a directory", parent)
			}
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := os.Mkdir(parent, 0o750); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	return nil
}

func extractFile(target string, source io.Reader, size int64, mode fs.FileMode) error {
	file, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode) //nolint:gosec // target is a cleaned archive path under the caller's root
	if err != nil {
		return err
	}
	written, copyErr := io.Copy(file, io.LimitReader(source, size))
	closeErr := file.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if written != size {
		return io.ErrUnexpectedEOF
	}
	return os.Chmod(target, mode)
}
