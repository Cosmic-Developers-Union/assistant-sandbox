// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux && amd64

package hostroot

import (
	"embed"
	"io"
	"sync"
)

//go:embed rootfs-amd64.tar.zst.part*
var sdkRoot embed.FS

var (
	archiveOnce sync.Once
	archiveData []byte
)

// Archive returns the compressed Debian SDK root filesystem.
func Archive() []byte {
	archiveOnce.Do(func() {
		parts, err := embeddedParts(sdkRoot, "rootfs-amd64.tar.zst.part*")
		if err != nil {
			return
		}
		data, err := io.ReadAll(parts)
		if err == nil {
			archiveData = data
		}
	})
	return archiveData
}
