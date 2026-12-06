// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
	"github.com/spf13/pflag"
)

// Split release builds set this to the SHA-256 of their default guest bundle.
var bundleDigest string

func cliRuntime() (sandbox.Runtime, error) {
	if bundle := os.Getenv("ASSISTANT_SANDBOX_BUNDLE"); bundle != "" {
		return sandbox.Runtime{Bundle: bundle}, nil
	}
	executable, err := os.Executable()
	if err != nil {
		return sandbox.Runtime{}, err
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return sandbox.Runtime{}, err
	}
	// Developer and older portable builds still carry their own image.
	if bundleDigest == "" {
		return sandbox.Runtime{Bundle: executable}, nil
	}
	directory := filepath.Dir(executable)
	asset := fmt.Sprintf("assistant-sandbox-core-%s-%s.bundle", runtime.GOOS, runtime.GOARCH)
	for _, candidate := range []string{
		filepath.Join(directory, ".assistant-sandbox-bundles", bundleDigest+".bundle"),
		filepath.Join(directory, asset),
	} {
		info, err := os.Stat(candidate)
		if err == nil && info.Mode().IsRegular() {
			return sandbox.Runtime{Bundle: candidate}, nil
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return sandbox.Runtime{}, err
		}
	}
	return sandbox.Runtime{}, fmt.Errorf("guest bundle missing; rerun the installer, put %s beside the CLI, or set ASSISTANT_SANDBOX_BUNDLE", asset)
}

func sdkMounts(volumes []diskMount) []sandbox.Mount {
	mounts := make([]sandbox.Mount, 0, len(volumes))
	for _, volume := range volumes {
		mounts = append(mounts, sandbox.Mount{Target: volume.target, Image: volume.image})
	}
	return mounts
}

func runSDKCLI(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	flags := pflag.NewFlagSet("assistant-sandbox exec", pflag.ContinueOnError)
	flags.SetInterspersed(false)
	flags.SetOutput(stderr)
	engine := flags.String("engine", "auto", "guest engine: auto, uml, or qemu")
	dir := flags.String("dir", "", "host workspace")
	readOnly := flags.Bool("read-only", false, "share the workspace read-only")
	disks := flags.StringArray("disk", nil, "QCOW2 system disk or /guest/mount=IMAGE")
	memory := flags.String("memory", "4g", "guest memory")
	timeout := flags.Int64("timeout-ms", 0, "per-command timeout in milliseconds")
	egress, publish := networkFlags(flags)
	help := flags.BoolP("help", "h", false, "show options")
	if err := flags.Parse(args); err != nil {
		return 1, err
	}
	if *help {
		_, _ = fmt.Fprintln(stdout, "Usage: assistant-sandbox exec [options] SCRIPT [SCRIPT ...]")
		flags.PrintDefaults()
		return 0, nil
	}
	if flags.NArg() == 0 || flags.NArg() > sandbox.MaxExecutions {
		return 1, fmt.Errorf("provide between 1 and %d scripts", sandbox.MaxExecutions)
	}
	if *timeout < 0 || *timeout > int64((1<<63-1)/time.Millisecond) {
		return 1, errors.New("invalid --timeout-ms")
	}
	bytes, err := parseMemory(*memory)
	if err != nil {
		return 1, err
	}
	system, mounts, err := parseDisks(*disks, *dir != "")
	if err != nil {
		return 1, err
	}
	r, err := cliRuntime()
	if err != nil {
		return 1, err
	}
	var output sync.Mutex
	session, err := r.Create(ctx, sandbox.Options{Engine: *engine,
		Directory: *dir, ReadOnly: *readOnly, System: system, Mounts: sdkMounts(mounts),
		MemoryMiB:   bytes >> 20,
		AllowEgress: *egress, Publish: *publish,
	}, lockedWriter{mu: &output, writer: stderr})
	if err != nil {
		return 1, err
	}
	defer func() { _ = session.Close() }()
	jobs := make([]*sandbox.Execution, 0, flags.NArg())
	for _, script := range flags.Args() {
		job, err := session.Exec(script, sandbox.ExecOptions{Timeout: time.Duration(*timeout) * time.Millisecond})
		if err != nil {
			return 1, err
		}
		jobs = append(jobs, job)
	}
	type result struct {
		code int
		err  error
	}
	results := make([]result, len(jobs))
	var workers sync.WaitGroup
	for i, job := range jobs {
		workers.Go(func() {
			results[i].code, results[i].err = reportExecution(ctx, job, len(jobs) > 1, &output, stdout, stderr)
		})
	}
	workers.Wait()
	if ctx.Err() != nil {
		return 130, nil
	}
	code := 0
	for _, result := range results {
		if result.err != nil {
			return 1, result.err
		}
		if code == 0 {
			code = result.code
		}
	}
	return code, session.Close()
}

type lockedWriter struct {
	mu     *sync.Mutex
	writer io.Writer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writer.Write(p)
}

func reportExecution(
	ctx context.Context, job *sandbox.Execution, label bool, lock *sync.Mutex, stdout, stderr io.Writer,
) (int, error) {
	for {
		event, err := job.Next(ctx)
		if err != nil {
			return 1, err
		}
		if event.Type == "finished" {
			truncated := event.StdoutTruncated || event.StderrTruncated
			if truncated {
				lock.Lock()
				_, _ = fmt.Fprintf(stderr, "assistant-sandbox exec: command %d output truncated\n", job.ID)
				lock.Unlock()
			}
			switch event.Outcome.Type {
			case "exited":
				if truncated && event.Outcome.Code == 0 {
					return 1, nil
				}
				return event.Outcome.Code, nil
			case "timed_out":
				return 124, nil
			case "cancelled":
				return 130, nil
			default:
				return 1, errors.New(event.Outcome.Message)
			}
		}
		writer := stdout
		if event.Stream == "stderr" {
			writer = stderr
		}
		lock.Lock()
		if label {
			_, _ = fmt.Fprintf(writer, "[%d] ", job.ID)
		}
		_, err = writer.Write(event.Data)
		lock.Unlock()
		if err != nil {
			return 1, err
		}
	}
}
