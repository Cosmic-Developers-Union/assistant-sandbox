// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Command buildimage packages a sparse ext4 core as a compressed QCOW2 asset.
package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/filesystem/qcowfs"
	"github.com/klauspost/compress/zstd"
)

func main() {
	if len(os.Args) != 3 && len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: buildimage root.ext4 root.qcow2.zst [root.index]")
		os.Exit(2)
	}
	var index string
	if len(os.Args) == 4 {
		index = os.Args[3]
	}
	if err := pack(os.Args[1], os.Args[2], index); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func pack(input, output, index string) error {
	source, err := os.Open(input) //nolint:gosec // Maintainer-provided image path.
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()
	stat, err := source.Stat()
	if err != nil {
		return err
	}
	image, err := qcowfs.NewImage(stat.Size())
	if err != nil {
		return err
	}
	var data, zero [64 << 10]byte
	for offset := int64(0); offset < image.Size(); offset += int64(len(data)) {
		n, err := io.ReadFull(source, data[:min(int64(len(data)), image.Size()-offset)])
		if err != nil {
			return err
		}
		if !bytes.Equal(data[:n], zero[:n]) {
			if _, err := image.WriteAt(data[:n], offset); err != nil {
				return err
			}
		}
	}
	destination, err := os.Create(output) //nolint:gosec // Maintainer-provided output path.
	if err != nil {
		return err
	}
	if index != "" {
		return errors.Join(writeFrames(image, destination, index), destination.Close())
	}
	compressed, err := zstd.NewWriter(destination, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedBetterCompression))
	if err != nil {
		return errors.Join(err, destination.Close())
	}
	_, err = image.WriteTo(compressed)
	return errors.Join(err, compressed.Close(), destination.Close())
}

// Write independent 4 MiB frames and record their encoded lengths. The guest
// opens the QCOW2 image through a ReaderAt and decodes only requested frames.
func writeFrames(image *qcowfs.Image, destination io.Writer, index string) error {
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedBetterCompression))
	if err != nil {
		return err
	}
	frames := &frameWriter{encoder: encoder, destination: destination}
	buffer := bufio.NewWriterSize(frames, 4<<20)
	if _, err := image.WriteTo(buffer); err != nil {
		return errors.Join(err, encoder.Close())
	}
	if err := errors.Join(buffer.Flush(), encoder.Close()); err != nil {
		return err
	}
	return os.WriteFile(index, frames.index, 0o644) //nolint:gosec // Maintainer-provided output path for embedded metadata.
}

type frameWriter struct {
	encoder     *zstd.Encoder
	destination io.Writer
	index       []byte
	encoded     []byte
}

func (writer *frameWriter) Write(data []byte) (int, error) {
	writer.encoded = writer.encoder.EncodeAll(data, writer.encoded[:0])
	_, err := writer.destination.Write(writer.encoded)
	if err != nil {
		return 0, err
	}
	writer.index = binary.LittleEndian.AppendUint32(writer.index, uint32(len(writer.encoded))) //nolint:gosec // Each frame contains at most 4 MiB.
	return len(data), nil
}
