// Package sandboxmcp exposes a local sandbox to an MCP client over stdio.
package sandboxmcp

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type session struct {
	ctx        context.Context
	runtime    sandbox.Runtime
	options    sandbox.Options
	desktop    bool
	diagnostic io.Writer

	bootMu      sync.Mutex
	guest       *sandbox.Sandbox
	cancelGuest context.CancelFunc
	shellMu     sync.Mutex
	shell       *sandbox.ShellSession
}

// Serve gives one MCP connection a sandbox that is started on its first tool call.
func Serve(ctx context.Context, runtime sandbox.Runtime, options sandbox.Options, desktop bool, version string,
	input io.Reader, output, diagnostic io.Writer,
) (err error) {
	s := &session{ctx: ctx, runtime: runtime, options: options, desktop: desktop, diagnostic: diagnostic}
	defer func() {
		if s.guest != nil {
			err = errors.Join(err, s.guest.Destroy())
			s.cancelGuest()
		}
	}()
	server := mcp.NewServer(&mcp.Implementation{Name: "assistant-sandbox", Version: version}, nil)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "shell_run",
		Description: "Run Bash in the sandbox. Calls share a working directory, variables, and functions until Bash exits.",
	}, s.runShell)
	if desktop {
		mcp.AddTool(server, &mcp.Tool{
			Name:        "desktop_frame",
			Description: "Apply input actions to the same sandbox desktop and return a PNG screenshot. Omit actions for a screenshot.",
		}, s.desktopFrame)
	}
	reader, ok := input.(io.ReadCloser)
	if !ok {
		reader = io.NopCloser(input)
	}
	err = server.Run(ctx, &mcp.IOTransport{Reader: reader, Writer: outputStream{output}, MaxLineLength: 512 << 10})
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return nil
	}
	return err
}

type outputStream struct{ io.Writer }

func (outputStream) Close() error { return nil }

func (s *session) sandbox(ctx context.Context) (*sandbox.Sandbox, error) {
	s.bootMu.Lock()
	defer s.bootMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.guest == nil {
		lifetime, cancel := context.WithCancel(context.WithoutCancel(s.ctx))
		stopBoot := context.AfterFunc(s.ctx, cancel)
		defer stopBoot()
		guest, err := s.runtime.Create(lifetime, s.options, s.diagnostic)
		if err != nil {
			cancel()
			return nil, err
		}
		if s.desktop {
			display, err := guest.Desktop(lifetime)
			if err != nil {
				err = errors.Join(err, guest.Destroy())
				cancel()
				return nil, err
			}
			display.Close()
		}
		s.guest = guest
		s.cancelGuest = cancel
	}
	return s.guest, ctx.Err()
}

type shellInput struct {
	Script    string `json:"script" jsonschema:"Bash script to execute"`
	TimeoutMS int    `json:"timeout_ms,omitempty" jsonschema:"Command timeout in milliseconds, default 30000 and maximum 300000"`
}

type shellOutput struct {
	Stdout          string `json:"stdout"`
	Stderr          string `json:"stderr"`
	Status          string `json:"status"`
	ExitCode        *int   `json:"exit_code,omitempty"`
	Message         string `json:"message,omitempty"`
	StdoutTruncated bool   `json:"stdout_truncated"`
	StderrTruncated bool   `json:"stderr_truncated"`
	ShellClosed     bool   `json:"shell_closed"`
}

func (s *session) runShell(ctx context.Context, _ *mcp.CallToolRequest, input shellInput) (*mcp.CallToolResult, shellOutput, error) {
	if input.TimeoutMS < 0 || input.TimeoutMS > 300_000 {
		return nil, shellOutput{}, errors.New("timeout_ms must be between 0 and 300000")
	}
	if input.TimeoutMS == 0 {
		input.TimeoutMS = 30_000
	}
	s.shellMu.Lock()
	defer s.shellMu.Unlock()
	guest, err := s.sandbox(ctx)
	if err != nil {
		return nil, shellOutput{}, err
	}
	if s.shell == nil {
		// Keep ownership even when the MCP request is cancelled during shell creation.
		s.shell, err = guest.OpenShell(s.ctx)
		if err != nil {
			return nil, shellOutput{}, err
		}
	}
	if err := errors.Join(ctx.Err(), s.ctx.Err()); err != nil {
		return nil, shellOutput{}, err
	}
	run, err := s.shell.Run(input.Script, sandbox.ExecOptions{Timeout: time.Duration(input.TimeoutMS) * time.Millisecond})
	if err != nil {
		return nil, shellOutput{}, err
	}
	shell := s.shell
	stop := context.AfterFunc(ctx, func() { _ = shell.Interrupt(run.ID) })
	defer stop()
	var stdout, stderr strings.Builder
	for {
		event, err := run.Next(s.ctx)
		if err != nil {
			return nil, shellOutput{}, err
		}
		if event.Type == "finished" {
			result := shellOutput{
				Stdout: stdout.String(), Stderr: stderr.String(), Status: event.Outcome.Type, Message: event.Outcome.Message,
				StdoutTruncated: event.StdoutTruncated, StderrTruncated: event.StderrTruncated, ShellClosed: event.ShellClosed,
			}
			if event.Outcome.Type == "exited" {
				result.ExitCode = &event.Outcome.Code
			}
			if event.ShellClosed {
				closeErr := shell.Close(s.ctx)
				s.shell = nil
				if closeErr != nil {
					return nil, result, closeErr
				}
			}
			return nil, result, ctx.Err()
		}
		if event.Stream == "stderr" {
			stderr.Write(event.Data)
		} else {
			stdout.Write(event.Data)
		}
	}
}

type desktopInput struct {
	Actions []sandbox.DesktopAction `json:"actions,omitempty" jsonschema:"Actions such as click, move, keypress, type, scroll, or drag"`
}

func (s *session) desktopFrame(ctx context.Context, _ *mcp.CallToolRequest, input desktopInput) (*mcp.CallToolResult, any, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	guest, err := s.sandbox(ctx)
	if err != nil {
		return nil, nil, err
	}
	display, err := guest.Desktop(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer display.Close()
	png, err := display.Frame(ctx, input.Actions...)
	if err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.ImageContent{Data: png, MIMEType: "image/png"}},
	}, nil, nil
}
