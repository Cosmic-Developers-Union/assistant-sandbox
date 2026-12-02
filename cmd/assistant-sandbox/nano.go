package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/nano"
	"github.com/spf13/pflag"
)

func runNano(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (code int, err error) {
	flags := pflag.NewFlagSet("assistant-sandbox nano", pflag.ContinueOnError)
	flags.SetOutput(stderr)
	script := flags.StringP("command", "c", "", "Run a Bash-compatible script")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return 0, nil
		}
		return 2, err
	}
	if flags.NArg() != 0 {
		return 2, errors.New("usage: assistant-sandbox nano [-c SCRIPT]")
	}
	sandbox, err := nano.Create(ctx)
	if err != nil {
		return 1, err
	}
	defer func() { err = errors.Join(err, sandbox.Destroy(context.Background())) }()
	if flags.Changed("command") {
		return sandbox.Run(ctx, script, stdin, stdout, stderr)
	}
	if !terminalPair(stdin, stdout) {
		return sandbox.Run(ctx, nil, stdin, stdout, stderr)
	}

	session, err := sandbox.Shell(ctx)
	if err != nil {
		return 1, err
	}
	defer func() { err = errors.Join(err, session.Close(context.Background())) }()
	input := bufio.NewScanner(stdin)
	input.Buffer(make([]byte, 4096), 64<<10)
	for {
		if _, err := fmt.Fprint(stdout, "nano$ "); err != nil {
			return 1, err
		}
		if !input.Scan() {
			return code, input.Err()
		}
		result, err := session.Step(ctx, input.Bytes())
		if err != nil {
			return 1, err
		}
		if _, err := stdout.Write(result.Data); err != nil {
			return 1, err
		}
		code = result.Status
		if result.Done {
			return code, nil
		}
	}
}
