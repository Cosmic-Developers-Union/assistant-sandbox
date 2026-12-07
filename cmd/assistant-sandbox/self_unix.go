// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !windows

package main

import "os"

func replaceStandalone(staged, executable string) error {
	return os.Rename(staged, executable)
}
