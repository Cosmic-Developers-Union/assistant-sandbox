// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package qcowfs

import (
	"bytes"
	"runtime"
	"testing"
)

func TestMemoryImageRoundTrip(t *testing.T) {
	image, err := NewImage(64 << 20)
	if err != nil {
		t.Fatal(err)
	}
	want := []byte("live QCOW2 bytes")
	offset := int64(clusterSize - 3)
	if _, err := image.WriteAt(want, offset); err != nil {
		t.Fatal(err)
	}
	var encoded bytes.Buffer
	if _, err := image.WriteTo(&encoded); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(encoded.Bytes(), []byte("QFI\xfb")) {
		t.Fatal("missing QCOW2 header")
	}
	disk, err := OpenImage(bytes.NewReader(encoded.Bytes()), int64(encoded.Len()))
	if err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(want))
	if _, err := disk.ReadAt(got, offset); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("read %q error=%v", got, err)
	}
	if _, err := disk.ReadAt(make([]byte, 496), 16); err != nil {
		t.Fatal(err)
	}
}

func TestDiscardImagesAfterSplitIO(t *testing.T) {
	// QCOW2 uses 64 KiB clusters and 8,192 entries per L2 table.
	const boundary = 512 << 20
	want := bytes.Repeat([]byte{0x5a}, 1024)
	before := runtime.NumGoroutine()
	for range 5 {
		image, err := NewImage(boundary + clusterSize)
		if err != nil {
			t.Fatal(err)
		}
		offset := int64(boundary - len(want)/2)
		if _, err := image.WriteAt(want, offset); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, len(want))
		if _, err := image.ReadAt(got, offset); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("split QCOW2 read=%x error=%v", got, err)
		}
	}
	runtime.GC()
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("goroutines grew from %d to %d after discarding images", before, after)
	}
}

func TestStoreReusesClearedBlocks(t *testing.T) {
	store, err := NewStore(2*clusterSize + 17)
	if err != nil {
		t.Fatal(err)
	}
	file := store.NewFile()
	if _, err := file.WriteAt([]byte("old data"), clusterSize+16); err != nil {
		t.Fatal(err)
	}
	buffer := bytes.Repeat([]byte{1}, clusterSize+16)
	if _, err := file.ReadAt(buffer, 0); err != nil || !bytes.Equal(buffer, make([]byte, len(buffer))) {
		t.Fatalf("sparse read failed: %v", err)
	}
	file.Release()
	replacement := store.NewFile()
	if _, err := replacement.WriteAt([]byte("new"), 0); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 24)
	if _, err := replacement.ReadAt(got, 0); err != nil || !bytes.Equal(got, append([]byte("new"), make([]byte, 21)...)) {
		t.Fatalf("recycled block contains %q: %v", got, err)
	}
}
