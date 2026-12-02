//go:build linux && amd64

// Command work runs the Responses tool harness inside the Linux guest.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

type request struct {
	Type    string            `json:"type"`
	CallID  string            `json:"call_id"`
	Action  json.RawMessage   `json:"action"`
	Actions []desktopAction   `json:"actions"`
	Pending []json.RawMessage `json:"pending_safety_checks"`
}

type response struct {
	Type            string `json:"type"`
	CallID          string `json:"call_id"`
	Output          any    `json:"output,omitempty"`
	MaxOutputLength *int   `json:"max_output_length,omitempty"`
	Code            string `json:"code,omitempty"`
	Message         string `json:"message,omitempty"`
}

func main() {
	if err := serve(os.Stdin, os.Stdout, os.Stderr); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func serve(input io.Reader, output, diagnostic io.Writer) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	desktop, err := startDesktop(ctx, diagnostic)
	if err != nil {
		return err
	}
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 16<<10), 1<<20)
	encoder := json.NewEncoder(output)
	for scanner.Scan() {
		if err := encoder.Encode(handle(ctx, desktop, scanner.Bytes())); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func handle(ctx context.Context, desktop *desktopSession, line []byte) response {
	var call request
	if err := json.Unmarshal(line, &call); err != nil {
		return fail(call, "invalid_request", err)
	}
	if call.CallID == "" {
		return fail(call, "invalid_request", errors.New("call_id is required"))
	}
	switch call.Type {
	case "shell_call":
		return handleShell(ctx, desktop.environment, call)
	case "computer_call":
		if len(call.Pending) > 0 {
			return fail(call, "approval_required", errors.New("computer call has pending safety checks"))
		}
		return desktop.handle(ctx, call)
	default:
		return fail(call, "invalid_request", errors.New("unsupported tool call"))
	}
}

func fail(call request, code string, err error) response {
	return response{Type: "error", CallID: call.CallID, Code: code, Message: err.Error()}
}
