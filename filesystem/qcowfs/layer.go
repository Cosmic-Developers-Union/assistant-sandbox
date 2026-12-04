// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package qcowfs

import (
	"errors"
	"io"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/errno"
)

// Layer presents a writable block device over an immutable QCOW2 image.
// A single block service owns the layer throughout a VM session.
type Layer struct {
	base, changes *Image
	dirty         []bool
	remaining     int64
	sector        [clusterSize]byte
}

func NewLayer(base *Image, dirtyBytes int64) (*Layer, error) {
	if base.Size()%clusterSize != 0 {
		return nil, errors.New("unaligned QCOW2 block device capacity")
	}
	changes, err := NewImage(base.Size())
	if err != nil {
		return nil, err
	}
	return &Layer{
		base: base, changes: changes, dirty: make([]bool, base.Size()/clusterSize),
		remaining: dirtyBytes / clusterSize,
	}, nil
}

func (layer *Layer) Size() int64 { return layer.base.Size() }

func (layer *Layer) ReadAt(data []byte, offset int64) (int, error) {
	if !layer.validRange(offset, len(data)) {
		return 0, io.EOF
	}
	read := 0
	for len(data) > 0 {
		size := min(len(data), int(clusterSize-offset%clusterSize))
		image := layer.base
		if layer.dirty[offset/clusterSize] {
			image = layer.changes
		}
		count, err := image.ReadAt(data[:size], offset)
		read += count
		if err != nil {
			return read, err
		}
		offset += int64(size)
		data = data[size:]
	}
	return read, nil
}

func (layer *Layer) WriteAt(data []byte, offset int64) (int, error) {
	if !layer.validRange(offset, len(data)) {
		return 0, io.ErrShortWrite
	}
	written := 0
	for len(data) > 0 {
		index, start := offset/clusterSize, offset%clusterSize
		size := min(len(data), int(clusterSize-start))
		if !layer.dirty[index] {
			if layer.remaining == 0 {
				return written, errno.NoSpace
			}
			cluster := layer.sector[:]
			if size != clusterSize {
				if _, err := layer.base.ReadAt(cluster, index*clusterSize); err != nil {
					return written, err
				}
				copy(cluster[start:], data[:size])
			} else {
				cluster = data[:size]
			}
			if _, err := layer.changes.WriteAt(cluster, index*clusterSize); err != nil {
				return written, err
			}
			layer.dirty[index] = true
			layer.remaining--
		} else if _, err := layer.changes.WriteAt(data[:size], offset); err != nil {
			return written, err
		}
		written += size
		offset += int64(size)
		data = data[size:]
	}
	return written, nil
}

func (layer *Layer) validRange(offset int64, length int) bool {
	return offset >= 0 && offset <= layer.Size() && int64(length) <= layer.Size()-offset
}

func (layer *Layer) Flush() error { return layer.changes.Flush() }
