// Package responses translates OpenAI tool calls to sandbox operations.
package responses

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
)

type request struct {
	Type    string                  `json:"type"`
	ID      string                  `json:"call_id"`
	Action  json.RawMessage         `json:"action"`
	Actions []sandbox.DesktopAction `json:"actions"`
	Checks  []json.RawMessage       `json:"pending_safety_checks"`
}

type shellCall struct {
	Commands []string `json:"commands"`
	Timeout  *uint64  `json:"timeout_ms"`
	Limit    *int     `json:"max_output_length"`
}

type shellResult struct {
	Stdout  string         `json:"stdout"`
	Stderr  string         `json:"stderr"`
	Outcome map[string]any `json:"outcome"`
}

type adapter struct {
	sandbox *sandbox.Sandbox
	shell   *sandbox.ShellSession
	desktop *sandbox.Desktop
}

// Serve processes Responses tool items on a caller-owned sandbox.
func Serve(ctx context.Context, guest *sandbox.Sandbox, input io.Reader, output io.Writer) error {
	display, err := guest.Desktop(ctx)
	if err != nil {
		return err
	}
	a := &adapter{sandbox: guest, desktop: display}
	defer func() {
		if a.shell != nil {
			_ = a.shell.Close(ctx)
		}
		a.desktop.Close()
	}()
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 8192), 1<<20)
	writer := json.NewEncoder(output)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var call request
		var result any
		if err := json.Unmarshal(scanner.Bytes(), &call); err != nil {
			result = failure(call.ID, "invalid_request", err)
		} else if call.ID == "" {
			result = failure(call.ID, "invalid_request", errors.New("call_id is required"))
		} else {
			result = a.handle(ctx, call)
		}
		if err := writer.Encode(result); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func (a *adapter) handle(ctx context.Context, call request) any {
	switch call.Type {
	case "shell_call":
		var action shellCall
		err := json.Unmarshal(call.Action, &action)
		if err == nil && (len(action.Commands) == 0 || len(action.Commands) > 32 ||
			action.Timeout != nil && *action.Timeout == 0 || action.Limit != nil && *action.Limit < 0) {
			err = errors.New("expected 1 to 32 scripts, a positive timeout and a nonnegative output limit")
		}
		if err != nil {
			return failure(call.ID, "invalid_request", err)
		}
		result := map[string]any{"type": "shell_call_output", "call_id": call.ID, "output": a.run(ctx, action)}
		if action.Limit != nil {
			result["max_output_length"] = *action.Limit
		}
		return result
	case "computer_call":
		if len(call.Checks) != 0 {
			return failure(call.ID, "approval_required", errors.New("computer call has pending safety checks"))
		}
		if len(call.Actions) == 0 && len(call.Action) != 0 && string(call.Action) != "null" {
			var action sandbox.DesktopAction
			if err := json.Unmarshal(call.Action, &action); err != nil {
				return failure(call.ID, "invalid_request", err)
			}
			call.Actions = append(call.Actions, action)
		}
		if len(call.Actions) < 1 || len(call.Actions) > 64 {
			return failure(call.ID, "invalid_request", errors.New("computer call requires 1 to 64 actions"))
		}
		png, err := a.desktop.Frame(ctx, call.Actions...)
		if err != nil {
			return failure(call.ID, "computer_error", err)
		}
		return map[string]any{
			"type": "computer_call_output", "call_id": call.ID,
			"output": map[string]string{
				"type": "computer_screenshot", "image_url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(png),
			},
		}
	default:
		return failure(call.ID, "invalid_request", errors.New("unsupported tool call"))
	}
}

func (a *adapter) run(ctx context.Context, call shellCall) []shellResult {
	timeout, limit := 60*time.Second, 4096
	if call.Timeout != nil {
		timeout = time.Duration(min(*call.Timeout, 300_000)) * time.Millisecond
	}
	if call.Limit != nil {
		limit = min(*call.Limit, 64<<10)
	}
	deadline := time.Now().Add(timeout)
	results := make([]shellResult, 0, len(call.Commands))
	for _, script := range call.Commands {
		left := time.Until(deadline)
		if left <= 0 {
			results = append(results, shellResult{Outcome: map[string]any{"type": "timeout"}})
			continue
		}
		result, err := a.command(ctx, script, sandbox.ExecOptions{Timeout: left, OutputLimit: &limit})
		if err != nil {
			result.Stderr = err.Error()
			result.Outcome = map[string]any{"type": "exit", "exit_code": 1}
		}
		results = append(results, result)
	}
	return results
}

func (a *adapter) command(ctx context.Context, script string, options sandbox.ExecOptions) (shellResult, error) {
	if a.shell == nil {
		shell, err := a.sandbox.OpenShell(ctx)
		if err != nil {
			return shellResult{}, err
		}
		a.shell = shell
	}
	job, err := a.shell.Run(script, options)
	if err != nil {
		return shellResult{}, err
	}
	var stdout, stderr strings.Builder
	for {
		event, err := job.Next(ctx)
		if err != nil {
			return shellResult{}, err
		}
		if event.Type == "output" {
			if event.Stream == "stderr" {
				_, _ = stderr.Write(event.Data)
			} else {
				_, _ = stdout.Write(event.Data)
			}
			continue
		}
		if event.ShellClosed {
			_ = a.shell.Close(ctx)
			a.shell = nil
		}
		outcome := map[string]any{"type": "exit", "exit_code": event.Outcome.Code}
		switch event.Outcome.Type {
		case "timed_out":
			outcome = map[string]any{"type": "timeout"}
		case "cancelled":
			outcome["exit_code"] = 130
		case "failed":
			outcome["exit_code"] = 1
			if stderr.Len() == 0 {
				stderr.WriteString(event.Outcome.Message)
			}
		}
		return shellResult{Stdout: stdout.String(), Stderr: stderr.String(), Outcome: outcome}, nil
	}
}

func failure(id, code string, err error) map[string]any {
	return map[string]any{"type": "error", "call_id": id, "code": code, "message": err.Error()}
}
