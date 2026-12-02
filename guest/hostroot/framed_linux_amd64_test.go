package hostroot

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestFramedImageReadAcrossFrameBoundary(t *testing.T) {
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	first := encoder.EncodeAll(bytes.Repeat([]byte{'a'}, imageFrameBytes), nil)
	second := encoder.EncodeAll([]byte("bc"), nil)
	if err := encoder.Close(); err != nil {
		t.Fatal(err)
	}
	var index [8]byte
	binary.LittleEndian.PutUint32(index[:4], uint32(len(first)))  //nolint:gosec // Encoded test frames fit in uint32.
	binary.LittleEndian.PutUint32(index[4:], uint32(len(second))) //nolint:gosec // Encoded test frames fit in uint32.
	encoded := bytes.NewReader(append(first, second...))
	parts := imageParts{readers: []io.ReaderAt{encoded}, size: encoded.Size()}
	image, err := newFramedImage(parts, index[:], imageFrameBytes+2)
	if err != nil {
		t.Fatal(err)
	}
	defer image.decoder.Close()
	var data [6]byte
	n, err := image.ReadAt(data[:], imageFrameBytes-2)
	if n != 4 || !errors.Is(err, io.EOF) || string(data[:n]) != "aabc" {
		t.Fatalf("read across frames = %q, %d, %v", data[:n], n, err)
	}
	if _, err := newFramedImage(parts, index[:4], imageFrameBytes+2); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("invalid index accepted: %v", err)
	}
}
