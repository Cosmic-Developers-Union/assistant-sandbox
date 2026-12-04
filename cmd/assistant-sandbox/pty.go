// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"io"
	"os"

	"golang.org/x/term"
)

func terminalPair(stdin io.Reader, stdout io.Writer) bool {
	input, inputOK := stdin.(*os.File)
	output, outputOK := stdout.(*os.File)
	return inputOK && outputOK &&
		term.IsTerminal(int(input.Fd())) &&
		term.IsTerminal(int(output.Fd()))
}
