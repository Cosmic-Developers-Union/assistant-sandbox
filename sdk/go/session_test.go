// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package sandbox

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"
	"time"
)

func TestRustSession(t *testing.T) {
	bundle := os.Getenv("ASSISTANT_SANDBOX_BUNDLE")
	if bundle == "" {
		t.Skip("run through make test to use the built bundle")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	session, err := (Runtime{Bundle: bundle}).Create(ctx, Options{}, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Destroy() })
	slow, err := session.Exec("printf ready; sleep 30", ExecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	event, err := slow.Next(ctx)
	if err != nil || string(event.Data) != "ready" {
		t.Fatalf("slow command: %+v %v", event, err)
	}
	fast, err := session.Exec("printf fast; printf '\\000\\377' >&2; exit 7", ExecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr []byte
	for {
		event, err = fast.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if event.Type == "finished" {
			break
		}
		if event.Stream == "stdout" {
			stdout = append(stdout, event.Data...)
		} else {
			stderr = append(stderr, event.Data...)
		}
	}
	if string(stdout) != "fast" || !bytes.Equal(stderr, []byte{0, 255}) || event.Outcome.Code != 7 {
		t.Fatalf("finished: stdout=%q stderr=%v event=%+v", stdout, stderr, event)
	}
	if err := session.Cancel(slow.ID); err != nil {
		t.Fatal(err)
	}
	event, err = slow.Next(ctx)
	if err != nil || event.Outcome.Type != "cancelled" {
		t.Fatalf("cancelled: %+v %v", event, err)
	}
	if err := session.Destroy(); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeRunDefaultsToCommandAndIgnoresInput(t *testing.T) {
	bundle := os.Getenv("ASSISTANT_SANDBOX_BUNDLE")
	if bundle == "" {
		t.Skip("run through make test to use the built bundle")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	input, writer := io.Pipe()
	defer func() { _ = input.Close(); _ = writer.Close() }()

	type result struct {
		code   int
		err    error
		output string
	}
	done := make(chan result, 1)
	go func() {
		var output bytes.Buffer
		code, err := (Runtime{Bundle: bundle}).Run(ctx, Options{Script: "printf ok"}, input, &output, os.Stderr)
		done <- result{code: code, err: err, output: output.String()}
	}()
	select {
	case result := <-done:
		if result.err != nil || result.code != 0 || result.output != "ok" {
			t.Fatalf("command: %+v", result)
		}
	case <-ctx.Done():
		t.Fatal("command waited for an open stdin pipe")
	}
}

func TestCancelSandboxDoesNotStopAnother(t *testing.T) {
	bundle := os.Getenv("ASSISTANT_SANDBOX_BUNDLE")
	if bundle == "" {
		t.Skip("run through make test to use the built bundle")
	}
	runtime := Runtime{Bundle: bundle}
	ctx, finish := context.WithTimeout(t.Context(), 20*time.Second)
	defer finish()
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	first, err := runtime.Create(cancelled, Options{MemoryMiB: 768}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Destroy() }()
	second, err := runtime.Create(ctx, Options{MemoryMiB: 768}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Destroy() }()
	cancel()
	if err := first.Destroy(); err != nil {
		t.Fatal(err)
	}
	job, err := second.Exec("printf alive", ExecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	output, err := job.Next(ctx)
	if err != nil || string(output.Data) != "alive" {
		t.Fatalf("second sandbox: %+v %v", output, err)
	}
	finished, err := job.Next(ctx)
	if err != nil || finished.Outcome.Type != "exited" || finished.Outcome.Code != 0 {
		t.Fatalf("second sandbox exit: %+v %v", finished, err)
	}
}
