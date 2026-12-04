// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package qcowfs

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"

	qcow2 "github.com/Cosmic-Developers-Union/assistant-sandbox/internal/third_party/qcow2lib"
)

const clusterSize = 64 << 10
const maxDiskSize = 16 << 30

// Image stores QCOW2 metadata and allocated clusters in memory.
type Image struct {
	mu       sync.Mutex
	child    *qcow2.BdrvChild
	storage  qcow2.Storage
	capacity int64
}

func NewImage(capacity int64) (*Image, error) {
	if capacity < clusterSize || capacity > maxDiskSize || capacity%512 != 0 {
		return nil, errors.New("invalid QCOW2 capacity")
	}
	storage := &sparseMemory{pages: make(map[int64][]byte), limit: capacity + 16<<20}
	options := map[string]any{
		qcow2.OPT_FMT: "qcow2", qcow2.OPT_SIZE: uint64(capacity), qcow2.OPT_STORAGE: storage,
	}
	if err := qcow2.Blk_Create("memory", options); err != nil {
		return nil, fmt.Errorf("create memory QCOW2: %w", err)
	}
	child, err := qcow2.Blk_Open("memory", options, qcow2.BDRV_O_RDWR)
	if err != nil {
		return nil, err
	}
	return &Image{child: child, storage: storage, capacity: capacity}, nil
}

// OpenImage reads a standalone image through its caller-owned ReaderAt.
func OpenImage(source io.ReaderAt, size int64) (*Image, error) {
	return openImage(&sparseMemory{source: source, size: size, limit: size}, 0)
}

// OpenWritable opens an existing image over caller-owned storage.
func OpenWritable(storage qcow2.Storage) (*Image, error) {
	return openImage(storage, qcow2.BDRV_O_RDWR)
}

func openImage(storage qcow2.Storage, flags int) (*Image, error) {
	size := storage.Size()
	if size < 4*clusterSize || size > maxDiskSize+16<<20 {
		return nil, errors.New("invalid QCOW2 file size")
	}
	var header [104]byte
	if _, err := storage.ReadAt(header[:], 0); err != nil {
		return nil, err
	}
	value := binary.BigEndian
	capacity := value.Uint64(header[24:32])
	if string(header[:4]) != "QFI\xfb" || value.Uint32(header[4:8]) != 3 ||
		value.Uint64(header[8:16]) != 0 || value.Uint32(header[16:20]) != 0 ||
		value.Uint32(header[20:24]) != 16 || capacity < clusterSize || capacity > maxDiskSize ||
		value.Uint32(header[32:36]) != 0 || value.Uint32(header[36:40]) != uint32((capacity+(512<<20)-1)/(512<<20)) ||
		value.Uint64(header[40:48]) != 3*clusterSize || value.Uint64(header[48:56]) != clusterSize ||
		value.Uint32(header[56:60]) != 1 || value.Uint32(header[60:64]) != 0 ||
		value.Uint64(header[72:80]) != 0 || value.Uint32(header[96:100]) != 4 {
		return nil, errors.New("unsupported QCOW2 layout")
	}
	options := map[string]any{qcow2.OPT_FMT: "qcow2", qcow2.OPT_STORAGE: storage}
	child, err := qcow2.Blk_Open("disk", options, flags)
	if err != nil {
		return nil, err
	}
	return &Image{child: child, storage: storage, capacity: int64(capacity)}, nil
}

func (image *Image) Size() int64 { return image.capacity }

func (image *Image) ReadAt(data []byte, offset int64) (int, error) {
	if offset < 0 || offset > image.capacity {
		return 0, io.EOF
	}
	chunk := data[:min(int64(len(data)), image.capacity-offset)]
	if len(chunk) == 0 {
		if len(data) == 0 {
			return 0, nil
		}
		return 0, io.EOF
	}
	image.mu.Lock()
	defer image.mu.Unlock()
	n, err := qcow2.Blk_Pread(image.child, uint64(offset), chunk, uint64(len(chunk)))
	if err == nil && len(data) != len(chunk) {
		err = io.EOF
	}
	return int(n), err //nolint:gosec // At most len(chunk) bytes were read.
}

func (image *Image) WriteAt(data []byte, offset int64) (int, error) {
	if offset < 0 || offset > image.capacity || int64(len(data)) > image.capacity-offset {
		return 0, io.ErrShortWrite
	}
	if len(data) == 0 {
		return 0, nil
	}
	image.mu.Lock()
	defer image.mu.Unlock()
	n, err := qcow2.Blk_Pwrite(image.child, uint64(offset), data, uint64(len(data)), 0)
	return int(n), err //nolint:gosec // At most len(data) bytes were written.
}

func (image *Image) Flush() error {
	image.mu.Lock()
	defer image.mu.Unlock()
	if err := qcow2.Blk_Flush(image.child); err != nil {
		return err
	}
	return image.storage.Sync()
}

func (image *Image) WriteTo(destination io.Writer) (int64, error) {
	image.mu.Lock()
	defer image.mu.Unlock()
	if err := qcow2.Blk_Flush(image.child); err != nil {
		return 0, err
	}
	return io.Copy(destination, io.NewSectionReader(image.storage, 0, image.storage.Size()))
}

type sparseMemory struct {
	pages  map[int64][]byte
	source io.ReaderAt
	size   int64
	limit  int64
}

func (memory *sparseMemory) Size() int64 { return memory.size }
func (memory *sparseMemory) Sync() error { return nil }

func (memory *sparseMemory) ReadAt(data []byte, offset int64) (int, error) {
	if memory.source != nil {
		return memory.source.ReadAt(data, offset)
	}
	if offset < 0 || offset > memory.size {
		return 0, io.EOF
	}
	count := min(int64(len(data)), memory.size-offset)
	block := data[:count]
	for len(block) > 0 {
		index, start := offset/clusterSize, offset%clusterSize
		n := min(int64(len(block)), clusterSize-start)
		if page := memory.pages[index]; page != nil {
			copy(block[:n], page[start:start+n])
		} else {
			clear(block[:n])
		}
		block = block[n:]
		offset += n
	}
	if count < int64(len(data)) {
		return int(count), io.EOF
	}
	return int(count), nil
}

func (memory *sparseMemory) WriteAt(data []byte, offset int64) (int, error) {
	if memory.source != nil || offset < 0 || offset > memory.limit || int64(len(data)) > memory.limit-offset {
		return 0, io.ErrShortWrite
	}
	count := len(data)
	for len(data) > 0 {
		index, start := offset/clusterSize, offset%clusterSize
		page := memory.pages[index]
		if page == nil {
			page = make([]byte, clusterSize)
			memory.pages[index] = page
		}
		n := copy(page[start:], data)
		data = data[n:]
		offset += int64(n)
	}
	memory.size = max(memory.size, offset)
	return count, nil
}
