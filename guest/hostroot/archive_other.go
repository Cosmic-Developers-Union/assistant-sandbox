// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !linux || !amd64

package hostroot

// ArchiveSHA256 is empty on platforms without an embedded SDK root filesystem.
const ArchiveSHA256 = ""

// Archive 在非 linux/amd64 构建中不可用；原生后端不会在这些平台注册。
func Archive() []byte { return nil }
