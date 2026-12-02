// Package sandbox exposes the Assistant Sandbox Rust runtime to Go.
package sandbox

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

// Runtime identifies a verified Assistant Sandbox image bundle.
// A published CLI contains a bundle and can be opened directly by every SDK.
type Runtime struct {
	Bundle string
}

type runner struct {
	command *exec.Cmd
	dir     string
	result  string
}

func (r Runtime) prepare(ctx context.Context, options Options) (_ *runner, err error) {
	if runtime.GOARCH != "amd64" || (runtime.GOOS != "linux" && runtime.GOOS != "windows") {
		return nil, fmt.Errorf("no Linux guest backend for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	bundle, err := filepath.Abs(r.Bundle)
	if err != nil {
		return nil, err
	}
	image, err := os.Open(bundle) //nolint:gosec // the caller supplies a trusted runtime bundle
	if err != nil {
		return nil, err
	}
	defer func() { _ = image.Close() }()
	core, err := runnerEntry(image)
	if err != nil {
		return nil, err
	}
	work, err := os.MkdirTemp("", "assistant-runtime-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(work)
		}
	}()
	name := "core"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	program := filepath.Join(work, name)
	file, err := os.OpenFile(program, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700) //nolint:gosec // owner-only executable in a private directory
	if err != nil {
		return nil, err
	}
	_, copyErr := io.Copy(file, core)
	if err := errors.Join(copyErr, file.Close()); err != nil {
		return nil, err
	}
	data, err := json.Marshal(options)
	if err != nil {
		return nil, err
	}
	config := filepath.Join(work, "config.json")
	if err := os.WriteFile(config, data, 0o600); err != nil {
		return nil, err
	}
	result := filepath.Join(work, "result")
	command := exec.CommandContext(ctx, program, bundle, config, result) //nolint:gosec // core is selected by the trusted image bundle
	if runtime.GOOS != "windows" {
		command.Cancel = func() error { return command.Process.Signal(syscall.SIGTERM) }
	}
	command.WaitDelay = 10 * time.Second
	return &runner{command: command, dir: work, result: result}, nil
}

func runnerEntry(image *os.File) (*io.SectionReader, error) {
	stat, err := image.Stat()
	if err != nil {
		return nil, err
	}
	var footer [24]byte
	if stat.Size() < int64(len(footer)) {
		return nil, errors.New("missing sandbox image bundle")
	}
	end := stat.Size() - int64(len(footer))
	if _, err := image.ReadAt(footer[:], end); err != nil {
		return nil, err
	}
	if !bytes.Equal(footer[16:], []byte("ASBPACK1")) {
		return nil, errors.New("missing sandbox image bundle")
	}
	start := binary.LittleEndian.Uint64(footer[:8])
	length := binary.LittleEndian.Uint64(footer[8:16])
	bound := uint64(end) //nolint:gosec // the footer fits within the file
	if length > 64<<10 || length > bound || start > bound-length {
		return nil, errors.New("invalid sandbox image bundle")
	}
	var entries map[string]struct {
		Offset uint64 `json:"offset"`
		Size   uint64 `json:"len"`
	}
	index := bound - length
	decoder := json.NewDecoder(io.NewSectionReader(image, int64(index), int64(length))) //nolint:gosec // index and length are bounded by file size
	if err := decoder.Decode(&entries); err != nil {
		return nil, err
	}
	core := entries["core"]
	if core.Size == 0 || core.Size > 32<<20 || core.Offset > index-start || core.Size > index-start-core.Offset {
		return nil, errors.New("invalid sandbox runtime entry")
	}
	return io.NewSectionReader(image, int64(start+core.Offset), int64(core.Size)), nil //nolint:gosec // the runtime entry fits within the file
}

// Run runs a single command by default. Stream modes also connect stdin.
func (r Runtime) Run(ctx context.Context, options Options, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if options.Mode == "" {
		options.Mode = ModeCommand
	}
	child, err := r.prepare(ctx, options)
	if err != nil {
		return 1, err
	}
	defer child.cleanup()
	if options.Mode != ModeCommand {
		child.command.Stdin = stdin
	}
	child.command.Stdout, child.command.Stderr = stdout, stderr
	if err := child.command.Start(); err != nil {
		return 1, err
	}
	return child.wait()
}

func (r *runner) wait() (int, error) {
	err := r.command.Wait()
	if text, readErr := os.ReadFile(r.result); readErr == nil && len(text) != 0 {
		return 1, errors.New(string(text))
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() >= 0 {
		return exit.ExitCode(), nil
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

func (r *runner) cleanup() { _ = os.RemoveAll(r.dir) }

func startTimeout(options Options) time.Duration {
	if runtime.GOOS == "windows" || options.Engine == "qemu" {
		return 60 * time.Second
	}
	return 12 * time.Second
}
