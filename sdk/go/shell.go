// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package sandbox

/*
#include "assistant_sandbox.h"
#include <stdlib.h>
*/
import "C"

import (
	"context"
	"runtime"
	"unsafe"
)

type ShellSession struct {
	ID     uint64
	handle *C.AsbShell
}

// OpenShell starts a persistent Bash session inside the sandbox.
func (s *Sandbox) OpenShell(ctx context.Context) (*ShellSession, error) {
	handle, err := waitingCall(ctx, func(timeout C.uint64_t) (*C.AsbShell, error) {
		defer runtime.KeepAlive(s)
		var handle *C.AsbShell
		err := bindingError(C.asb_sandbox_open_shell(s.handle, timeout, &handle))
		return handle, err
	}, func(handle *C.AsbShell) { C.asb_free_shell(handle) })
	if err != nil {
		return nil, err
	}
	shell := &ShellSession{ID: uint64(C.asb_shell_id(handle)), handle: handle}
	runtime.AddCleanup(shell, func(handle *C.AsbShell) { C.asb_free_shell(handle) }, handle)
	return shell, nil
}

func (s *ShellSession) Run(script string, options ExecOptions) (*Execution, error) {
	defer runtime.KeepAlive(s)
	text, timeout, limit, err := executionOptions(script, options)
	if err != nil {
		return nil, err
	}
	defer C.free(unsafe.Pointer(text))
	var handle *C.AsbExecution
	if err := bindingError(C.asb_shell_run(s.handle, text, timeout, limit, &handle)); err != nil {
		return nil, err
	}
	return execution(handle), nil
}

func (s *ShellSession) Interrupt(id uint64) error {
	defer runtime.KeepAlive(s)
	return bindingError(C.asb_shell_interrupt(s.handle, C.uint64_t(id)))
}

func (s *ShellSession) Close(ctx context.Context) error {
	_, err := waitingCall(ctx, func(timeout C.uint64_t) (struct{}, error) {
		defer runtime.KeepAlive(s)
		return struct{}{}, bindingError(C.asb_shell_close(s.handle, timeout))
	}, nil)
	return err
}
