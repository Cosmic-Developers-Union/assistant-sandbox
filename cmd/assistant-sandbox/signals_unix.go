// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !windows

package main

import (
	"os"
	"syscall"
)

func interruptSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT}
}
