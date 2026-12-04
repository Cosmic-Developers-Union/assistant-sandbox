// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package qcowfs

import (
	"io"
	"sync"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/errno"
)

// Store allocates blocks for regular files in a single temporary QCOW2 image.
type Store struct {
	mu    sync.Mutex
	image *Image
	next  int64
	free  []int64
}

func NewStore(capacity int64) (*Store, error) {
	image, err := NewImage(capacity - capacity%clusterSize)
	if err != nil {
		return nil, err
	}
	return &Store{image: image}, nil
}

func (store *Store) NewFile() *File {
	return &File{store: store, blocks: make(map[int64]int64)}
}

type File struct {
	store  *Store
	blocks map[int64]int64
}

func (file *File) ReadAt(data []byte, offset int64) (int, error) {
	if offset < 0 {
		return 0, errno.Invalid
	}
	file.store.mu.Lock()
	defer file.store.mu.Unlock()
	count := 0
	for len(data) > 0 {
		index, start := offset/clusterSize, offset%clusterSize
		size := min(int64(len(data)), clusterSize-start)
		if block, ok := file.blocks[index]; ok {
			n, err := file.store.image.ReadAt(data[:size], block+start)
			if err != nil {
				return count + n, err
			}
		} else {
			clear(data[:size])
		}
		data = data[size:]
		offset += size
		count += int(size)
	}
	return count, nil
}

var emptyPage [clusterSize]byte

func (file *File) WriteAt(data []byte, offset int64) (int, error) {
	if offset < 0 {
		return 0, errno.Invalid
	}
	file.store.mu.Lock()
	defer file.store.mu.Unlock()
	count := 0
	for len(data) > 0 {
		index, start := offset/clusterSize, offset%clusterSize
		size := min(int64(len(data)), clusterSize-start)
		block, ok := file.blocks[index]
		if !ok {
			var err error
			block, err = file.store.allocate()
			if err != nil {
				return count, err
			}
			file.blocks[index] = block
		}
		n, err := file.store.image.WriteAt(data[:size], block+start)
		count += n
		if err != nil {
			return count, err
		}
		if int64(n) != size {
			return count, io.ErrShortWrite
		}
		data = data[size:]
		offset += size
	}
	return count, nil
}

func (store *Store) allocate() (int64, error) {
	if last := len(store.free) - 1; last >= 0 {
		block := store.free[last]
		if _, err := store.image.WriteAt(emptyPage[:], block); err != nil {
			return 0, err
		}
		store.free = store.free[:last]
		return block, nil
	}
	if store.next+clusterSize > store.image.Size() {
		return 0, errno.NoSpace
	}
	block := store.next
	store.next += clusterSize
	return block, nil
}

func (file *File) Truncate(size int64) error {
	if size < 0 {
		return errno.Invalid
	}
	file.store.mu.Lock()
	defer file.store.mu.Unlock()
	last, end := size/clusterSize, size%clusterSize
	if block, ok := file.blocks[last]; ok && end != 0 {
		if _, err := file.store.image.WriteAt(emptyPage[end:], block+end); err != nil {
			return err
		}
		last++
	}
	for index, block := range file.blocks {
		if index >= last {
			file.store.free = append(file.store.free, block)
			delete(file.blocks, index)
		}
	}
	return nil
}

func (file *File) Release() { _ = file.Truncate(0) }
