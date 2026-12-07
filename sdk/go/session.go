// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package sandbox

/*
#include "assistant_sandbox.h"
#include <stdlib.h>
*/
import "C"

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"runtime"
	"sync"
	"time"
	"unsafe"
)

type ExecOptions struct {
	Timeout     time.Duration
	OutputLimit *int
}

type Outcome struct {
	Type    string `json:"type"`
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type Event struct {
	Type            string          `json:"type"`
	Stream          string          `json:"stream"`
	Data            []byte          `json:"data"`
	Outcome         Outcome         `json:"outcome"`
	StdoutTruncated bool            `json:"stdout_truncated"`
	StderrTruncated bool            `json:"stderr_truncated"`
	ShellClosed     bool            `json:"shell_closed"`
	Value           json.RawMessage `json:"value"`
	Error           string          `json:"error"`
}

type Sandbox struct {
	handle *C.AsbSandbox
	closed func() error
}

type Execution struct {
	ID     uint64
	handle *C.AsbExecution
}

// Session is the historical name of a running Sandbox.
type Session = Sandbox

func (r Runtime) Open(ctx context.Context, options Options, diagnostics io.Writer) (*Sandbox, error) {
	return r.Create(ctx, options, diagnostics)
}

// Create boots a sandbox and waits for its command channel.
func (r Runtime) Create(ctx context.Context, options Options, diagnostics io.Writer) (*Sandbox, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if options.UpdateLayer == "" {
		options.UpdateLayer = r.UpdateLayer
	}
	if options.QemuEngine == "" {
		options.QemuEngine = r.QemuEngine
	}
	var handle *C.AsbSandbox
	if err := launchConfig(r.Bundle, options, func(bundle, config *C.char) C.AsbError {
		return C.asb_sandbox_start(bundle, config, &handle)
	}); err != nil {
		return nil, err
	}
	var diagnosticsHandle *C.AsbDiagnostics
	if err := bindingError(C.asb_sandbox_diagnostics(handle, &diagnosticsHandle)); err != nil {
		C.asb_free_sandbox(handle)
		return nil, err
	}
	go func() {
		defer C.asb_free_diagnostics(diagnosticsHandle)
		_ = copyStream(diagnostics, sandboxDiagnostics{diagnosticsHandle})
	}()

	sandbox := &Sandbox{handle: handle}
	stopped := make(chan struct{})
	stopWatch := context.AfterFunc(ctx, func() {
		C.asb_sandbox_stop(handle)
		close(stopped)
	})
	type cleanup struct {
		handle *C.AsbSandbox
		wait   func()
	}
	cancelWatch := func() {
		if !stopWatch() {
			<-stopped
		}
	}
	cleanupWatch := sync.OnceFunc(cancelWatch)
	runtime.AddCleanup(sandbox, func(cleanup cleanup) {
		cleanup.wait()
		C.asb_free_sandbox(cleanup.handle)
	}, cleanup{handle: handle, wait: cleanupWatch})
	sandbox.closed = sync.OnceValue(func() error {
		defer cleanupWatch()
		return bindingError(C.asb_sandbox_destroy(handle))
	})
	ready, cancel := context.WithTimeout(ctx, startTimeout(options))
	defer cancel()
	_, err := poll(ready, func(ms C.uint64_t) (struct{}, error) {
		return struct{}{}, bindingError(C.asb_sandbox_ready(sandbox.handle, ms))
	})
	if err != nil {
		C.asb_sandbox_stop(sandbox.handle)
		return nil, errors.Join(err, sandbox.Destroy())
	}
	return sandbox, nil
}

type sandboxDiagnostics struct{ handle *C.AsbDiagnostics }

func (d sandboxDiagnostics) Read(data []byte) (int, error) {
	var count C.size_t
	err := bindingError(C.asb_diagnostics_read(d.handle, (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(data))), C.size_t(len(data)), &count))
	if err == nil && count == 0 && len(data) != 0 {
		err = io.EOF
	}
	return int(count), err
}

func (s *Sandbox) Exec(script string, options ExecOptions) (*Execution, error) {
	defer runtime.KeepAlive(s)
	text, timeout, limit, err := executionOptions(script, options)
	if err != nil {
		return nil, err
	}
	defer C.free(unsafe.Pointer(text))
	var handle *C.AsbExecution
	if err := bindingError(C.asb_sandbox_exec(s.handle, text, timeout, limit, &handle)); err != nil {
		return nil, err
	}
	return execution(handle), nil
}

func (s *Sandbox) Cancel(id uint64) error {
	defer runtime.KeepAlive(s)
	return bindingError(C.asb_sandbox_cancel(s.handle, C.uint64_t(id)))
}

func (s *Sandbox) Close() error { return s.Destroy() }

func (s *Sandbox) Destroy() error {
	defer runtime.KeepAlive(s)
	return s.closed()
}

func execution(handle *C.AsbExecution) *Execution {
	job := &Execution{ID: uint64(C.asb_execution_id(handle)), handle: handle}
	runtime.AddCleanup(job, func(handle *C.AsbExecution) { C.asb_free_execution(handle) }, handle)
	return job
}

// Next returns the next output chunk or terminal status of this command.
func (e *Execution) Next(ctx context.Context) (Event, error) {
	defer runtime.KeepAlive(e)
	return poll(ctx, func(timeout C.uint64_t) (Event, error) {
		var event C.AsbEvent
		if err := bindingError(C.asb_execution_next(e.handle, timeout, &event)); err != nil {
			return Event{}, err
		}
		data := takeBytes(event.data)
		switch event.kind {
		case C.ASB_OUTPUT:
			stream := "stdout"
			if event.stream == 2 {
				stream = "stderr"
			}
			return Event{Type: "output", Stream: stream, Data: data}, nil
		case C.ASB_FINISHED:
			var outcome Outcome
			switch event.outcome {
			case C.ASB_EXITED:
				outcome = Outcome{Type: "exited", Code: int(event.code)}
			case C.ASB_CANCELLED:
				outcome = Outcome{Type: "cancelled"}
			case C.ASB_TIMED_OUT:
				outcome = Outcome{Type: "timed_out"}
			case C.ASB_FAILED:
				outcome = Outcome{Type: "failed", Message: string(data)}
			}
			return Event{
				Type: "finished", Outcome: outcome, StdoutTruncated: event.stdout_truncated != 0,
				StderrTruncated: event.stderr_truncated != 0, ShellClosed: event.shell_closed != 0,
			}, nil
		default:
			return Event{}, errors.New("unknown sandbox event")
		}
	})
}
