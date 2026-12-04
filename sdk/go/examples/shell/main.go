// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"

	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
)

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: shell BUNDLE")
	}
	if err := run(os.Args[1]); err != nil {
		log.Fatal(err)
	}
}

func run(bundle string) (err error) {
	ctx := context.Background()
	runtime := sandbox.Runtime{Bundle: bundle}
	guest, err := runtime.Create(ctx, sandbox.Options{}, os.Stderr)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, guest.Destroy()) }()
	shell, err := guest.OpenShell(ctx)
	if err != nil {
		return err
	}
	for _, script := range []string{"cd /tmp; greeting=hello", `printf '%s from %s\n' "$greeting" "$PWD"`} {
		job, err := shell.Run(script, sandbox.ExecOptions{})
		if err != nil {
			return err
		}
		for {
			event, err := job.Next(ctx)
			if err != nil {
				return err
			}
			if event.Type == "finished" {
				if event.Outcome.Type != "exited" || event.Outcome.Code != 0 {
					return fmt.Errorf("script failed: %+v", event.Outcome)
				}
				break
			}
			if event.Stream == "stdout" {
				_, _ = os.Stdout.Write(event.Data)
			} else {
				_, _ = os.Stderr.Write(event.Data)
			}
		}
	}
	return nil
}
