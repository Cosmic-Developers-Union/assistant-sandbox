// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package memfs

import "io"

// FileStorage provides sparse data for an inode on its first write.
type FileStorage interface {
	io.ReaderAt
	io.WriterAt
	Truncate(int64) error
	Release()
}

// SetFileStorage assigns a backend for copy-on-write file contents. Existing
// contents remain the read-only input until a file is modified.
func (f *FS) SetFileStorage(totalBytes int64, create func() FileStorage) {
	f.st.mu.Lock()
	defer f.st.mu.Unlock()
	f.st.newStorage = create
	f.st.maxTotalBytes = totalBytes
}

func (node *inode) size() int64 {
	if node.storage != nil {
		return node.storageSize
	}
	return int64(len(node.data))
}

func (node *inode) readContent(data []byte, offset int64) (int, error) {
	if node.storage != nil {
		return node.storage.ReadAt(data, offset)
	}
	return copy(data, node.data[offset:]), nil
}

func (f *FS) promote(node *inode) error {
	if f.st.newStorage == nil || node.storage != nil {
		return nil
	}
	storage := f.st.newStorage()
	if len(node.data) > 0 {
		count, err := storage.WriteAt(node.data, 0)
		if err != nil || count != len(node.data) {
			storage.Release()
			if err == nil {
				err = io.ErrShortWrite
			}
			return err
		}
	}
	node.storageSize = int64(len(node.data))
	node.storage = storage
	node.data = nil
	return nil
}

func (f *FS) writeContent(node *inode, data []byte, offset int64) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	if err := f.promote(node); err != nil {
		return 0, err
	}
	if node.storage != nil {
		count, err := node.storage.WriteAt(data, offset)
		if count > 0 {
			node.storageSize = max(node.storageSize, offset+int64(count))
		}
		return count, err
	}
	if end := offset + int64(len(data)); end > int64(len(node.data)) {
		grown := make([]byte, end)
		copy(grown, node.data)
		node.data = grown
	}
	return copy(node.data[offset:], data), nil
}

func (f *FS) resizeContent(node *inode, size int64) error {
	if size == 0 && node.storage == nil {
		node.data = nil
		return nil
	}
	if size == node.size() {
		return nil
	}
	if err := f.promote(node); err != nil {
		return err
	}
	if node.storage != nil {
		if err := node.storage.Truncate(size); err != nil {
			return err
		}
		node.storageSize = size
	} else if size > int64(len(node.data)) {
		grown := make([]byte, size)
		copy(grown, node.data)
		node.data = grown
	} else {
		node.data = node.data[:size]
	}
	return nil
}

func (node *inode) releaseContent() {
	if node.storage != nil {
		node.storage.Release()
		node.storage = nil
		node.storageSize = 0
	}
	node.data = nil
}
