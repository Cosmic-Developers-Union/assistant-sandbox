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
	"unsafe"
)

// Desktop controls the display inside its existing sandbox.
type Desktop struct {
	sandbox *Sandbox
	owns    bool
	handle  *C.AsbDesktop
}

// Point describes a position in guest pixels.
type Point struct {
	X int `json:"x,omitempty"`
	Y int `json:"y,omitempty"`
}

// DesktopAction is one input event on the guest display.
type DesktopAction struct {
	Type string `json:"type"`
	Point
	Button  string   `json:"button,omitempty"`
	Keys    []string `json:"keys,omitempty"`
	Path    []Point  `json:"path,omitempty"`
	Text    string   `json:"text,omitempty"`
	ScrollX int      `json:"scroll_x,omitempty"`
	ScrollY int      `json:"scroll_y,omitempty"`
}

func (s *Sandbox) Desktop(ctx context.Context) (*Desktop, error) {
	handle, err := waitingCall(ctx, func(timeout C.uint64_t) (*C.AsbDesktop, error) {
		defer runtime.KeepAlive(s)
		var handle *C.AsbDesktop
		err := bindingError(C.asb_sandbox_desktop(s.handle, timeout, &handle))
		return handle, err
	}, func(handle *C.AsbDesktop) { C.asb_free_desktop(handle) })
	if err != nil {
		return nil, err
	}
	d := &Desktop{sandbox: s, handle: handle}
	runtime.AddCleanup(d, func(handle *C.AsbDesktop) { C.asb_free_desktop(handle) }, handle)
	return d, nil
}

// CreateDesktop creates a sandbox and opens its display.
func (r Runtime) CreateDesktop(ctx context.Context, options Options, diagnostics io.Writer) (*Desktop, error) {
	s, err := r.Create(ctx, options, diagnostics)
	if err != nil {
		return nil, err
	}
	d, err := s.Desktop(ctx)
	if err != nil {
		return nil, errors.Join(err, s.Destroy())
	}
	d.owns = true
	return d, nil
}

// Frame applies the supplied actions and returns the current screen as PNG.
func (d *Desktop) Frame(ctx context.Context, actions ...DesktopAction) ([]byte, error) {
	if actions == nil {
		actions = []DesktopAction{}
	}
	config, err := json.Marshal(actions)
	if err != nil {
		return nil, err
	}
	return waitingCall(ctx, func(timeout C.uint64_t) ([]byte, error) {
		defer runtime.KeepAlive(d)
		list := C.CString(string(config))
		defer C.free(unsafe.Pointer(list))
		var bytes C.AsbBytes
		if err := bindingError(C.asb_desktop_frame(d.handle, list, timeout, &bytes)); err != nil {
			return nil, err
		}
		return takeBytes(bytes), nil
	}, nil)
}

// OpenVNC returns a bidirectional RFB stream connected to this display.
func (d *Desktop) OpenVNC(ctx context.Context) (io.ReadWriteCloser, error) {
	defer runtime.KeepAlive(d)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var handle *C.AsbVnc
	if err := bindingError(C.asb_desktop_open_vnc(d.handle, &handle)); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	stream := &vncStream{handle: handle, ctx: ctx, cancel: cancel}
	runtime.AddCleanup(stream, func(handle *C.AsbVnc) { C.asb_free_vnc(handle) }, handle)
	return stream, nil
}

func (d *Desktop) Close() {
	defer runtime.KeepAlive(d)
	C.asb_desktop_close(d.handle)
}

func (d *Desktop) Destroy() error {
	d.Close()
	if d.owns {
		return d.sandbox.Destroy()
	}
	return nil
}

type vncStream struct {
	handle *C.AsbVnc
	ctx    context.Context
	cancel context.CancelFunc
	close  sync.Once
	read   sync.Mutex
	buffer []byte
}

func (v *vncStream) Read(data []byte) (int, error) {
	defer runtime.KeepAlive(v)
	if len(data) == 0 {
		return 0, nil
	}
	v.read.Lock()
	defer v.read.Unlock()
	if len(v.buffer) == 0 {
		chunk, err := poll(v.ctx, func(timeout C.uint64_t) ([]byte, error) {
			var bytes C.AsbBytes
			if err := bindingError(C.asb_vnc_read(v.handle, timeout, &bytes)); err != nil {
				return nil, err
			}
			return takeBytes(bytes), nil
		})
		if err != nil {
			return 0, err
		}
		v.buffer = chunk
	}
	count := copy(data, v.buffer)
	v.buffer = v.buffer[count:]
	return count, nil
}

func (v *vncStream) Write(data []byte) (int, error) {
	defer runtime.KeepAlive(v)
	written := 0
	for len(data) != 0 {
		if err := v.ctx.Err(); err != nil {
			return written, err
		}
		size := min(len(data), 8192)
		if err := bindingError(C.asb_vnc_write(v.handle, (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(data))), C.size_t(size))); err != nil {
			return written, err
		}
		written += size
		data = data[size:]
	}
	return written, nil
}

func (v *vncStream) Close() error {
	defer runtime.KeepAlive(v)
	var err error
	v.close.Do(func() {
		v.cancel()
		err = bindingError(C.asb_vnc_close(v.handle))
	})
	return err
}
