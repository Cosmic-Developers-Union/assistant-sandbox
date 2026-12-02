//go:build !linux || !amd64

package main

import (
	"context"
	"fmt"
	"runtime"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/platform/filesystem"
)

func runAMD64CLI(context.Context, nativeCLIConfig, *filesystem.QCOWDisk, uint64, bool, bool) (int, error) {
	return 1, fmt.Errorf("no Linux guest backend for %s/%s", runtime.GOOS, runtime.GOARCH)
}
