// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package nano runs a Bash-compatible shell and a virtual filesystem in-process.
package nano

import (
	"context"
	"errors"
	"io"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/deployment/native"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/filesystem/memfs"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/guest/rootfs"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/userland/shell"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/fd"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/fs"
	"mvdan.cc/sh/v3/interp"
)

const Workspace = rootfs.WorkRoot

// Sandbox owns one lightweight filesystem and command runtime.
type Sandbox struct {
	runtime *native.Runtime
}

// Create initializes an empty workspace and an independent command runtime.
func Create(ctx context.Context) (*Sandbox, error) {
	runtime, err := native.New(ctx, native.Options{RealClock: true})
	if err != nil {
		return nil, err
	}
	return &Sandbox{runtime: runtime}, nil
}

func (s *Sandbox) Filesystem() fs.System { return s.runtime.FS }

// Shell creates an interpreter with its own shell state and the sandbox's
// shared filesystem. Close the interpreter when its session is finished.
func (s *Sandbox) Shell(ctx context.Context) (*shell.Slot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	parent, err := s.runtime.Kernel.Begin(s.runtime.Parent.ID, "bash", nil, Workspace, s.runtime.Env, fd.Streams{})
	if err != nil {
		return nil, err
	}
	return shell.NewSlot(s.runtime.Kernel, parent, Workspace, nil) //nolint:staticcheck // Nano uses the Go Bash-compatible interpreter.
}

// Run executes a Bash script. A nil script reads the script from stdin.
func (s *Sandbox) Run(ctx context.Context, script *string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	var source string
	if script == nil {
		data, err := io.ReadAll(io.LimitReader(stdin, (64<<10)+1))
		if err != nil {
			return 1, err
		}
		source = string(data)
	} else {
		source = *script
	}
	if len(source) > 64<<10 {
		return 2, errors.New("script size is limited to 64 KiB")
	}
	parent, err := s.runtime.Kernel.Begin(s.runtime.Parent.ID, "bash", nil, Workspace, s.runtime.Env, fd.Streams{})
	if err != nil {
		return 1, err
	}
	err = shell.Run(ctx, s.runtime.Kernel, parent, source, Workspace, nil, stdin, stdout, stderr)
	if status, ok := errors.AsType[interp.ExitStatus](err); ok {
		return int(status), nil
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

func (s *Sandbox) Destroy(ctx context.Context) error { return s.runtime.Kernel.Close(ctx) }

// Snapshot serializes the in-memory filesystem, including the workspace.
func (s *Sandbox) Snapshot(ctx context.Context) ([]byte, error) {
	snapshot, err := s.runtime.FS.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return snapshot.(memfs.Encodable).Encode(ctx)
}

// Restore installs a previously saved Nano filesystem.
func (s *Sandbox) Restore(ctx context.Context, data []byte) error {
	snapshot, err := memfs.DecodeSnapshot(ctx, data)
	if err != nil {
		return err
	}
	return snapshot.Restore(ctx, s.runtime.FS)
}
