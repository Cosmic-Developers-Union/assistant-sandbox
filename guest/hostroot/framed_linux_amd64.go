package hostroot

import (
	"embed"
	"encoding/binary"
	"io"
	"io/fs"
	"slices"

	"github.com/klauspost/compress/zstd"
)

const (
	imagePartBytes  = 64 << 20 // split-rootfs.sh
	imageFrameBytes = 4 << 20  // buildimage
)

type imageParts struct {
	readers []io.ReaderAt
	size    int64
}

func openImageParts(assets embed.FS, pattern string) (imageParts, error) {
	var parts imageParts
	names, err := fs.Glob(assets, pattern)
	if err != nil {
		return parts, err
	}
	for i, name := range names {
		file, err := assets.Open(name)
		if err != nil {
			return parts, err
		}
		info, err := file.Stat()
		if err != nil {
			return parts, err
		}
		reader, ok := file.(io.ReaderAt)
		size := info.Size()
		if !ok || size <= 0 || size > imagePartBytes || (i < len(names)-1 && size != imagePartBytes) {
			return parts, ErrInvalidArchive
		}
		parts.readers = append(parts.readers, reader)
		parts.size += size
	}
	return parts, nil
}

func (parts imageParts) ReadAt(data []byte, offset int64) (int, error) {
	if offset < 0 || offset > parts.size {
		return 0, io.EOF
	}
	n := 0
	for len(data) > 0 && offset < parts.size {
		start := offset % imagePartBytes
		length := min(int64(len(data)), imagePartBytes-start, parts.size-offset)
		read, err := parts.readers[offset/imagePartBytes].ReadAt(data[:length], start)
		n += read
		if err != nil {
			return n, err
		}
		data = data[read:]
		offset += int64(read)
	}
	if len(data) > 0 {
		return n, io.EOF
	}
	return n, nil
}

type decodedFrame struct {
	number int64
	data   []byte
}

// Reads are serialized by the owning QCOW2 image. The bounded cache keeps
// recently accessed regions available without inflating the complete rootfs.
type framedImage struct {
	parts   imageParts
	offsets []int64
	size    int64
	decoder *zstd.Decoder
	encoded []byte
	cache   [32]decodedFrame
}

func newFramedImage(parts imageParts, index []byte, size int64) (*framedImage, error) {
	frames := (size + imageFrameBytes - 1) / imageFrameBytes
	if size <= 0 || int64(len(index)) != frames*4 {
		return nil, ErrInvalidArchive
	}
	offsets := make([]int64, frames+1)
	for i := range frames {
		length := int64(binary.LittleEndian.Uint32(index[i*4:]))
		if length <= 0 || length > 2*imageFrameBytes {
			return nil, ErrInvalidArchive
		}
		offsets[i+1] = offsets[i] + length
	}
	if offsets[frames] != parts.size {
		return nil, ErrInvalidArchive
	}
	decoder, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxMemory(8<<20), zstd.WithDecodeAllCapLimit(true))
	if err != nil {
		return nil, err
	}
	return &framedImage{parts: parts, offsets: offsets, size: size, decoder: decoder}, nil
}

func (image *framedImage) ReadAt(data []byte, offset int64) (int, error) {
	if offset < 0 || offset > image.size {
		return 0, io.EOF
	}
	n := 0
	for len(data) > 0 && offset < image.size {
		number := offset / imageFrameBytes
		frame, err := image.frame(number)
		if err != nil {
			return n, err
		}
		read := copy(data, frame[offset%imageFrameBytes:])
		n += read
		data = data[read:]
		offset += int64(read)
	}
	if len(data) > 0 {
		return n, io.EOF
	}
	return n, nil
}

func (image *framedImage) frame(number int64) ([]byte, error) {
	entry := &image.cache[number%int64(len(image.cache))]
	if entry.number == number && len(entry.data) > 0 {
		return entry.data, nil
	}
	offset, end := image.offsets[number], image.offsets[number+1]
	length := int(end - offset) //nolint:gosec // Encoded lengths are bounded when the index is opened.
	image.encoded = slices.Grow(image.encoded[:0], length)[:length]
	if _, err := image.parts.ReadAt(image.encoded, offset); err != nil {
		return nil, err
	}
	expected := min(int64(imageFrameBytes), image.size-number*imageFrameBytes)
	buffer := slices.Grow(entry.data[:0], int(expected)) //nolint:gosec // Frame size is at most 4 MiB.
	entry.data = nil
	decoded, err := image.decoder.DecodeAll(image.encoded, buffer[:0:expected])
	if err != nil {
		return nil, err
	}
	if int64(len(decoded)) != expected {
		return nil, ErrInvalidArchive
	}
	entry.number, entry.data = number, decoded
	return decoded, nil
}
