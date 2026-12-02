package main

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"path"
	"strings"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/filesystem/memfs"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/platform/filesystem"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/clock"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/errno"
	vmfs "github.com/Cosmic-Developers-Union/assistant-sandbox/vm/fs"
)

func umlImportPortable(ctx context.Context, disk *filesystem.QCOWDisk) ([]byte, error) {
	root, err := memfs.New(&clock.Virtual{}, memfs.Options{})
	if err != nil {
		return nil, err
	}
	found, err := disk.Load(ctx, root)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.New("the portable disk disappeared during migration")
	}
	var buffer bytes.Buffer
	archive := tar.NewWriter(&buffer)
	for _, directory := range []string{"/root", "/home", "/work"} {
		if err := umlArchiveTree(ctx, archive, root, directory, nil); err != nil && !errors.Is(err, errno.NotFound) {
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func umlArchiveTree(ctx context.Context, archive *tar.Writer, root *memfs.FS, name string, info fs.FileInfo) error {
	if info == nil {
		var err error
		info, err = root.Stat(ctx, name)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errors.New("portable disk home or workspace is not a directory")
		}
	}
	var target string
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		var err error
		target, err = root.Readlink(ctx, name)
		if err != nil {
			return err
		}
	case !info.IsDir() && !info.Mode().IsRegular():
		return nil
	}
	header, err := tar.FileInfoHeader(info, target)
	if err != nil {
		return err
	}
	header.Name = strings.TrimPrefix(name, "/")
	if name == "/work" || strings.HasPrefix(name, "/work/") {
		header.Name = "var/lib/assistant/legacy-" + header.Name
	}
	if metadata, ok := info.Sys().(*vmfs.Metadata); ok {
		header.Uid, header.Gid = int(metadata.UID), int(metadata.GID)
	}
	if err := archive.WriteHeader(header); err != nil {
		return err
	}
	if info.IsDir() {
		entries, err := root.ReadDir(ctx, name)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			child, err := entry.Info()
			if err != nil {
				return err
			}
			if err := umlArchiveTree(ctx, archive, root, path.Join(name, entry.Name()), child); err != nil {
				return err
			}
		}
	} else if info.Mode().IsRegular() {
		file, err := root.Open(ctx, name, 0, 0)
		if err != nil {
			return err
		}
		_, err = io.Copy(archive, file)
		return errors.Join(err, file.Close())
	}
	return nil
}
