package sandbox

import (
	"context"
	"errors"
	"sync"
)

// ShellSession owns one Bash interpreter inside a sandbox.
type ShellSession struct {
	ID      uint64
	sandbox *Sandbox
	lock    sync.Mutex
	closed  bool
}

func (s *Sandbox) OpenShell(ctx context.Context) (*ShellSession, error) {
	var opened struct {
		Session uint64 `json:"session"`
	}
	if err := s.call(ctx, "shell_open", map[string]any{}, &opened); err != nil {
		return nil, err
	}
	return &ShellSession{ID: opened.Session, sandbox: s}, nil
}

// Run queues a script in this interpreter and returns its output and exit events.
func (s *ShellSession) Run(script string, options ExecOptions) (*Execution, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	if s.closed {
		return nil, errors.New("shell session is closed")
	}
	return s.sandbox.execute(s.ID, script, options)
}

// Interrupt stops an execution running or queued in this shell.
func (s *ShellSession) Interrupt(id uint64) error { return s.sandbox.Cancel(id) }

func (s *ShellSession) Close(ctx context.Context) error {
	s.lock.Lock()
	defer s.lock.Unlock()
	if s.closed {
		return nil
	}
	if err := s.sandbox.call(ctx, "shell_close", map[string]any{"session": s.ID}, nil); err != nil {
		return err
	}
	s.closed = true
	return nil
}
