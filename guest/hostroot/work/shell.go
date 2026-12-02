//go:build linux && amd64

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

type shellAction struct {
	Commands        []string `json:"commands"`
	TimeoutMS       *int     `json:"timeout_ms"`
	MaxOutputLength *int     `json:"max_output_length"`
}

type shellResult struct {
	Stdout  string       `json:"stdout"`
	Stderr  string       `json:"stderr"`
	Outcome shellOutcome `json:"outcome"`
}

type shellOutcome struct {
	Type     string `json:"type"`
	ExitCode *int   `json:"exit_code,omitempty"`
}

func handleShell(ctx context.Context, environment []string, call request) response {
	var action shellAction
	if err := json.Unmarshal(call.Action, &action); err != nil {
		return fail(call, "invalid_request", err)
	}
	if len(action.Commands) == 0 || len(action.Commands) > 32 {
		return fail(call, "invalid_request", errors.New("commands must contain between 1 and 32 items"))
	}
	milliseconds, limit := 60_000, 4096
	if action.TimeoutMS != nil {
		if *action.TimeoutMS <= 0 {
			return fail(call, "invalid_request", errors.New("timeout_ms must be positive"))
		}
		milliseconds = min(*action.TimeoutMS, 300_000)
	}
	if action.MaxOutputLength != nil {
		if *action.MaxOutputLength < 0 {
			return fail(call, "invalid_request", errors.New("max_output_length cannot be negative"))
		}
		limit = min(*action.MaxOutputLength, 64<<10)
	}
	batch, cancel := context.WithTimeout(ctx, time.Duration(milliseconds)*time.Millisecond)
	defer cancel()
	results := make([]shellResult, 0, len(action.Commands))
	for _, command := range action.Commands {
		results = append(results, runShell(batch, environment, command, limit))
	}
	return response{Type: "shell_call_output", CallID: call.CallID, Output: results, MaxOutputLength: action.MaxOutputLength}
}

func runShell(ctx context.Context, environment []string, command string, limit int) shellResult {
	process := exec.CommandContext(ctx, "/bin/bash", "--noprofile", "--norc", "-c", command) //nolint:gosec // Commands intentionally execute within the guest, never on the host.
	process.Env = environment
	process.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	process.WaitDelay = 250 * time.Millisecond
	process.Cancel = func() error {
		err := syscall.Kill(-process.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	stdout, stderr := cappedBuffer{limit: limit}, cappedBuffer{limit: limit}
	process.Stdout, process.Stderr = &stdout, &stderr
	err := process.Run()
	result := shellResult{Stdout: stdout.data.String(), Stderr: stderr.data.String()}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		result.Outcome.Type = "timeout"
		return result
	}
	code := 1
	if process.ProcessState != nil {
		code = process.ProcessState.ExitCode()
		if status, ok := process.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			code = 128 + int(status.Signal())
		}
	} else if err != nil && result.Stderr == "" {
		_, _ = stderr.Write([]byte(err.Error()))
		result.Stderr = stderr.data.String()
	}
	result.Outcome = shellOutcome{Type: "exit", ExitCode: &code}
	return result
}

type cappedBuffer struct {
	data  bytes.Buffer
	limit int
}

func (buffer *cappedBuffer) Write(data []byte) (int, error) {
	_, _ = buffer.data.Write(data[:min(len(data), buffer.limit-buffer.data.Len())])
	return len(data), nil
}
