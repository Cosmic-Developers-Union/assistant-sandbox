// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package filesystem

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/filesystem/memfs"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/filesystem/qcowfs"
	"github.com/gofrs/flock"
	"github.com/klauspost/compress/zstd"
)

const snapshotMagic = "ASQCOW01"
const maxSnapshotSize = 1 << 30

// QCOWDisk holds an exclusive lease on a user-selected image path.
type QCOWDisk struct {
	path string
	lock *flock.Flock
}

func OpenQCOWDisk(path string) (*QCOWDisk, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	lock := flock.New(absolute + ".lock")
	claimed, err := lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !claimed {
		return nil, errors.New("the QCOW2 disk is in use")
	}
	return &QCOWDisk{path: absolute, lock: lock}, nil
}

func (disk *QCOWDisk) Close() error { return disk.lock.Close() }

// Image opens a standalone disk read-only. The caller owns the returned file.
func (disk *QCOWDisk) Image() (*qcowfs.Image, *os.File, error) {
	info, err := os.Lstat(disk.path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.New("--disk must be a regular QCOW2 file")
	}
	file, err := os.Open(disk.path) //nolint:gosec // Disk path explicitly authorized by the CLI caller.
	if err != nil {
		return nil, nil, err
	}
	image, err := qcowfs.OpenImage(file, info.Size())
	if err != nil {
		return nil, nil, errors.Join(err, file.Close())
	}
	return image, file, nil
}

// WritableFile opens the original file without following a changed path.
func (disk *QCOWDisk) WritableFile() (*os.File, error) {
	info, err := os.Lstat(disk.path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("--disk must be a regular QCOW2 file")
	}
	file, err := os.OpenFile(disk.path, os.O_RDWR, 0) //nolint:gosec // Disk path explicitly authorized by the CLI caller.
	if err != nil {
		return nil, err
	}
	opened, err := file.Stat()
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	if !os.SameFile(info, opened) {
		return nil, errors.Join(errors.New("QCOW2 disk changed while opening it"), file.Close())
	}
	return file, nil
}

// ReadWriteQCOW opens a leased QCOW2 file for direct block I/O.
func ReadWriteQCOW(file *os.File) (*qcowfs.Image, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	return qcowfs.OpenWritable(&qcowFile{File: file, size: info.Size()})
}

// Initialize publishes a complete template on first use.
func (disk *QCOWDisk) Initialize(ctx context.Context, template *qcowfs.Image) error {
	return disk.publishFile(ctx, func(file *os.File) error {
		_, err := template.WriteTo(file)
		return err
	}, false)
}

// QCOWMigration holds the candidate image until the guest has imported the snapshot.
type QCOWMigration struct {
	File  *os.File
	Image *qcowfs.Image

	disk      *QCOWDisk
	original  os.FileInfo
	published bool
}

func (disk *QCOWDisk) StageMigration(ctx context.Context, source *os.File, template *qcowfs.Image) (*QCOWMigration, error) {
	original, err := source.Stat()
	if err != nil {
		return nil, err
	}
	file, err := disk.stageFile(ctx, func(file *os.File) error {
		_, err := template.WriteTo(file)
		return err
	})
	if err != nil {
		return nil, err
	}
	migration := &QCOWMigration{File: file, disk: disk, original: original}
	migration.Image, err = ReadWriteQCOW(file)
	if err != nil {
		return nil, errors.Join(err, migration.Close())
	}
	return migration, nil
}

func (migration *QCOWMigration) Commit(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := migration.Image.Flush(); err != nil {
		return err
	}
	path := migration.disk.path
	current, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(current, migration.original) {
		return errors.New("QCOW2 disk changed during migration")
	}
	backup := path + ".riscv64.bak"
	if err := os.Link(path, backup); err == nil {
		defer func() {
			if !migration.published {
				_ = os.Remove(backup)
			}
		}()
	} else if !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(backup)
	if err != nil {
		return err
	}
	if !os.SameFile(info, migration.original) {
		return errors.New("the RISC-V disk backup path is already in use")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(migration.File.Name(), path); err != nil {
		return err
	}
	migration.published = true
	return nil
}

func (migration *QCOWMigration) Close() error {
	err := migration.File.Close()
	if !migration.published {
		err = errors.Join(err, os.Remove(migration.File.Name()))
	}
	return err
}

// IsPortableSnapshot identifies the earlier RISC-V snapshot payload.
func IsPortableSnapshot(image *qcowfs.Image) (bool, error) {
	var header [8]byte
	_, err := image.ReadAt(header[:], 0)
	return string(header[:]) == snapshotMagic, err
}

func (disk *QCOWDisk) Load(ctx context.Context, root *memfs.FS) (found bool, err error) {
	image, file, err := disk.Image()
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	var header [16]byte
	if _, err := image.ReadAt(header[:], 0); err != nil {
		return false, err
	}
	length := binary.BigEndian.Uint64(header[8:])
	if string(header[:8]) != snapshotMagic || length == 0 || length > maxSnapshotSize {
		return false, errors.New("QCOW2 does not contain an assistant-sandbox filesystem")
	}
	if int64(length) > image.Size()-int64(len(header)) {
		return false, io.ErrUnexpectedEOF
	}
	reader, err := zstd.NewReader(io.NewSectionReader(image, int64(len(header)), int64(length)),
		zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(maxSnapshotSize))
	if err != nil {
		return false, err
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, maxSnapshotSize+1))
	if err != nil {
		return false, err
	}
	if len(data) > maxSnapshotSize {
		return false, errors.New("QCOW2 filesystem snapshot is too large")
	}
	snapshot, err := memfs.DecodeSnapshot(ctx, data)
	if err != nil {
		return false, err
	}
	if err := snapshot.Restore(ctx, root); err != nil {
		return false, err
	}
	return true, nil
}

func (disk *QCOWDisk) Save(ctx context.Context, root *memfs.FS) error {
	snapshot, err := root.Snapshot(ctx)
	if err != nil {
		return err
	}
	encoded, err := snapshot.(memfs.Encodable).Encode(ctx)
	if err != nil {
		return err
	}
	if len(encoded) > maxSnapshotSize {
		return errors.New("filesystem snapshot is too large")
	}
	compressor, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		return err
	}
	defer func() { _ = compressor.Close() }()
	content := compressor.EncodeAll(encoded, nil)
	if len(content) > maxSnapshotSize {
		return errors.New("compressed filesystem snapshot is too large")
	}
	const chunkSize = 64 << 10
	image, err := qcowfs.NewImage(max(int64(64<<20), int64(len(content)+chunkSize+15)&^int64(chunkSize-1)))
	if err != nil {
		return err
	}
	var header [16]byte
	copy(header[:8], snapshotMagic)
	binary.BigEndian.PutUint64(header[8:], uint64(len(content)))
	if _, err := image.WriteAt(header[:], 0); err != nil {
		return err
	}
	for offset := 0; offset < len(content); offset += chunkSize {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := image.WriteAt(content[offset:min(offset+chunkSize, len(content))], int64(offset+len(header))); err != nil {
			return err
		}
	}

	return disk.publish(ctx, func(file *os.File) error {
		_, err := image.WriteTo(file)
		return err
	})
}

type qcowFile struct {
	*os.File
	size int64
}

func (file *qcowFile) Size() int64 { return file.size }

func (file *qcowFile) WriteAt(data []byte, offset int64) (int, error) {
	count, err := file.File.WriteAt(data, offset)
	file.size = max(file.size, offset+int64(count))
	return count, err
}

func (disk *QCOWDisk) publish(ctx context.Context, write func(*os.File) error) error {
	return disk.publishFile(ctx, write, true)
}

func (disk *QCOWDisk) publishFile(ctx context.Context, write func(*os.File) error, replace bool) error {
	file, err := disk.stageFile(ctx, write)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	if err := errors.Join(file.Close(), ctx.Err()); err != nil {
		return fmt.Errorf("write persistent QCOW2: %w", err)
	}
	if !replace {
		return os.Link(file.Name(), disk.path)
	}
	return os.Rename(file.Name(), disk.path)
}

func (disk *QCOWDisk) stageFile(ctx context.Context, write func(*os.File) error) (*os.File, error) {
	file, err := os.CreateTemp(filepath.Dir(disk.path), ".assistant-qcow2-*.tmp")
	if err != nil {
		return nil, err
	}
	if err := errors.Join(write(file), file.Sync(), ctx.Err()); err != nil {
		return nil, fmt.Errorf("write persistent QCOW2: %w", errors.Join(err, file.Close(), os.Remove(file.Name())))
	}
	return file, nil
}
