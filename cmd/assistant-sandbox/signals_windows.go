// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build windows

package main

import "os"

func interruptSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}
