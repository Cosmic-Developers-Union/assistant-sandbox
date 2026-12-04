// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package filesystem

import (
	"path/filepath"
	"testing"
)

func TestQCOWDiskRejectsConcurrentWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.qcow2")
	disk, err := OpenQCOWDisk(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = disk.Close() }()
	if second, err := OpenQCOWDisk(path); err == nil {
		_ = second.Close()
		t.Fatal("a second writer acquired the disk")
	}
}
