// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestTerminalPairRejectsNonFiles(t *testing.T) {
	if terminalPair(strings.NewReader(""), &bytes.Buffer{}) {
		t.Fatal("内存流不应启用宿主 PTY")
	}
}
