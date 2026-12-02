// Command buildimage packages a sparse ext4 core as a compressed QCOW2 asset.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/filesystem/qcowfs"
	"github.com/klauspost/compress/zstd"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: buildimage root.ext4 root.qcow2.zst")
		os.Exit(2)
	}
	if err := pack(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func pack(input, output string) error {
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
	compressed, err := zstd.NewWriter(destination, zstd.WithEncoderConcurrency(1))
	if err != nil {
		return errors.Join(err, destination.Close())
	}
	_, err = image.WriteTo(compressed)
	return errors.Join(err, compressed.Close(), destination.Close())
}
