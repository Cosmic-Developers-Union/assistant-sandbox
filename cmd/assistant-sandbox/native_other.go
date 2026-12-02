//go:build !linux || !amd64

package main

import (
	"context"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/instance"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/platform/filesystem"
)

func runNativeCLI(ctx context.Context, backend instance.BackendInstance, config nativeCLIConfig) (bool, int, error) {
	return false, 0, nil
}

func runAMD64CLI(context.Context, nativeCLIConfig, *filesystem.QCOWDisk, uint64, bool, bool) (bool, int, error) {
	return false, 0, nil
}
