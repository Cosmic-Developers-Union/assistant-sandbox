// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package sandbox exposes the Assistant Sandbox Rust runtime to Go.
package sandbox

/*
#cgo CFLAGS: -I${SRCDIR}/../../rust/bindings/go
#cgo linux,amd64,!asb_musl LDFLAGS: -L${SRCDIR}/../../rust/target/x86_64-unknown-linux-gnu/release -lassistant_sandbox_go -ldl -lpthread -lm
#cgo linux,amd64,asb_musl LDFLAGS: -L${SRCDIR}/../../rust/target/x86_64-unknown-linux-musl/release -lassistant_sandbox_go -ldl -lpthread -lm -lunwind
#cgo windows,amd64 LDFLAGS: -L${SRCDIR}/../../rust/target/x86_64-pc-windows-gnu/release -lassistant_sandbox_go -lws2_32 -lbcrypt -lntdll -luserenv -lkernel32 -ladvapi32 -lcrypt32 -lsecur32 -liphlpapi -luser32
#include <stdlib.h>
#include "assistant_sandbox.h"
*/
import "C"

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unsafe"
)

// Runtime identifies a verified sandbox image bundle. The CLI includes one.
type Runtime struct {
	Bundle      string
	QemuEngine  string
	UpdateLayer string
}

// PrepareQEMU caches the supplied image and engine assets before guest startup.
func PrepareQEMU(bundle, engine string) error {
	if strings.ContainsRune(bundle, 0) || strings.ContainsRune(engine, 0) {
		return errors.New("invalid QEMU asset path")
	}
	image, archive := C.CString(bundle), C.CString(engine)
	defer C.free(unsafe.Pointer(image))
	defer C.free(unsafe.Pointer(archive))
	return bindingError(C.asb_prepare_qemu(image, archive))
}

type console struct{ handle *C.AsbConsole }

func bindingError(result C.AsbError) error {
	if result.status == C.ASB_OK {
		return nil
	}
	message := string(takeBytes(result.message))
	switch result.status {
	case C.ASB_TIMEOUT:
		return context.DeadlineExceeded
	case C.ASB_EOF:
		return io.EOF
	default:
		return errors.New(message)
	}
}

func takeBytes(data C.AsbBytes) []byte {
	defer C.asb_free_bytes(data)
	return C.GoBytes(unsafe.Pointer(data.data), C.int(data.len)) //nolint:gosec // Rust bounds these buffers
}

func launchConfig(bundle string, options Options, start func(*C.char, *C.char) C.AsbError) error {
	path, err := filepath.Abs(bundle)
	if err != nil {
		return err
	}
	if strings.ContainsRune(path, 0) {
		return errors.New("invalid sandbox image path")
	}
	data, err := json.Marshal(options)
	if err != nil {
		return err
	}
	image, config := C.CString(path), C.CString(string(data))
	defer C.free(unsafe.Pointer(image))
	defer C.free(unsafe.Pointer(config))
	return bindingError(start(image, config))
}

func (c *console) read(stream C.uint8_t, bytes []byte) (int, error) {
	defer runtime.KeepAlive(c)
	var count C.size_t
	err := bindingError(C.asb_console_read(c.handle, stream, (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(bytes))), C.size_t(len(bytes)), &count))
	if err == nil && count == 0 && len(bytes) != 0 {
		err = io.EOF
	}
	return int(count), err
}

func (c *console) Write(bytes []byte) (int, error) {
	defer runtime.KeepAlive(c)
	err := bindingError(C.asb_console_write(c.handle, (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(bytes))), C.size_t(len(bytes))))
	if err != nil {
		return 0, err
	}
	return len(bytes), nil
}

type stream struct {
	console *console
	index   C.uint8_t
}

func (s stream) Read(bytes []byte) (int, error) { return s.console.read(s.index, bytes) }

func copyStream(output io.Writer, input io.Reader) error {
	if output == nil {
		output = io.Discard
	}
	_, err := io.Copy(output, input)
	return err
}

// Run runs a single command by default. Stream modes also connect stdin.
func (r Runtime) Run(ctx context.Context, options Options, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if err := ctx.Err(); err != nil {
		return 1, err
	}
	if options.Mode == "" {
		options.Mode = ModeCommand
	}
	if options.UpdateLayer == "" {
		options.UpdateLayer = r.UpdateLayer
	}
	if options.QemuEngine == "" {
		options.QemuEngine = r.QemuEngine
	}
	var handle *C.AsbConsole
	if err := launchConfig(r.Bundle, options, func(bundle, config *C.char) C.AsbError {
		return C.asb_console_start(bundle, config, &handle)
	}); err != nil {
		return 1, err
	}
	c := &console{handle: handle}
	runtime.AddCleanup(c, func(handle *C.AsbConsole) { C.asb_free_console(handle) }, handle)
	defer runtime.KeepAlive(c)
	stop := context.AfterFunc(ctx, func() {
		C.asb_console_stop(c.handle)
		runtime.KeepAlive(c)
	})
	defer stop()
	if stdin == nil || options.Mode == ModeCommand {
		C.asb_console_eof(handle)
	} else {
		fromCaller, toGuest := io.Pipe()
		defer func() { _ = fromCaller.Close() }()
		go func() { _ = toGuest.CloseWithError(copyStream(toGuest, stdin)) }()
		go func() {
			_ = copyStream(c, fromCaller)
			C.asb_console_eof(c.handle)
			runtime.KeepAlive(c)
		}()
	}
	output := make(chan error, 2)
	drain := func(w io.Writer, index C.uint8_t) {
		err := copyStream(w, stream{c, index})
		if err != nil {
			C.asb_console_stop(c.handle)
			_ = copyStream(io.Discard, stream{c, index})
		}
		output <- err
	}
	go drain(stdout, 1)
	go drain(stderr, 2)
	var code C.int = 1
	err := bindingError(C.asb_console_wait(handle, &code))
	return int(code), errors.Join(ctx.Err(), err, <-output, <-output)
}

func startTimeout(options Options) time.Duration {
	if runtime.GOOS == "windows" || options.Engine == "qemu" {
		return 60 * time.Second
	}
	return 12 * time.Second
}

func timeoutMillis(ctx context.Context) C.uint64_t {
	if deadline, ok := ctx.Deadline(); ok {
		return C.uint64_t(max(time.Until(deadline).Milliseconds(), 1))
	}
	return 30_000
}

func poll[T any](ctx context.Context, read func(C.uint64_t) (T, error)) (T, error) {
	for {
		if err := ctx.Err(); err != nil {
			var zero T
			return zero, err
		}
		value, err := read(min(timeoutMillis(ctx), 50))
		if !errors.Is(err, context.DeadlineExceeded) {
			return value, err
		}
	}
}

// waitingCall keeps cancellation responsive while Rust completes the request.
func waitingCall[T any](ctx context.Context, call func(C.uint64_t) (T, error), discard func(T)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	type result struct {
		value T
		err   error
	}
	response := make(chan result)
	go func() {
		value, err := call(timeoutMillis(ctx))
		select {
		case response <- result{value, err}:
		case <-ctx.Done():
			if err == nil && discard != nil {
				discard(value)
			}
		}
	}()
	select {
	case result := <-response:
		return result.value, result.err
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}

func executionOptions(script string, options ExecOptions) (*C.char, C.uint64_t, C.size_t, error) {
	limit := 64 << 10
	if options.OutputLimit != nil {
		limit = *options.OutputLimit
	}
	if strings.ContainsRune(script, 0) || len(script) > maxScript || limit < 0 || limit > maxOutput || options.Timeout < 0 {
		return nil, 0, 0, errors.New("invalid script, output limit or timeout")
	}
	timeout := options.Timeout.Milliseconds()
	if options.Timeout > 0 {
		timeout = max(timeout, 1)
	}
	return C.CString(script), C.uint64_t(timeout), C.size_t(limit), nil //nolint:gosec // timeout is nonnegative
}
