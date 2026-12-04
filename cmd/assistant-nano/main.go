// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/internal/nanocli"
	"golang.org/x/term"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	interactive := term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
	code, err := nanocli.Run(ctx, os.Args[1:], interactive, os.Stdin, os.Stdout, os.Stderr)
	cancel()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "assistant-nano: %v\n", err)
	}
	os.Exit(code)
}
