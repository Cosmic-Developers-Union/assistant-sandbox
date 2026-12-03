package sandbox

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
)

// Desktop controls the display inside its existing sandbox.
type Desktop struct {
	sandbox *Sandbox
	owns    bool
	closed  atomic.Bool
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
	if err := s.call(ctx, "desktop_open", map[string]any{}, nil); err != nil {
		return nil, err
	}
	return &Desktop{sandbox: s}, nil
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
	if d.closed.Load() {
		return nil, errors.New("desktop is closed")
	}
	if actions == nil {
		actions = []DesktopAction{}
	}
	var frame struct {
		PNG []byte `json:"png"`
	}
	err := d.sandbox.call(ctx, "desktop_frame", map[string]any{"actions": actions}, &frame)
	return frame.PNG, err
}

// OpenVNC returns a bidirectional RFB stream connected to this display.
func (d *Desktop) OpenVNC(ctx context.Context) (io.ReadWriteCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.closed.Load() {
		return nil, errors.New("desktop is closed")
	}
	connection, err := d.sandbox.request("vnc_open", map[string]any{})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	return &vncStream{sandbox: d.sandbox, connection: connection, ctx: ctx, cancel: cancel}, nil
}

func (d *Desktop) Close() { d.closed.Store(true) }

func (d *Desktop) Destroy() error {
	d.Close()
	if d.owns {
		return d.sandbox.Destroy()
	}
	return nil
}

type vncStream struct {
	sandbox    *Sandbox
	connection *Execution
	ctx        context.Context
	cancel     context.CancelFunc
	close      sync.Once
	buffer     []byte
}

func (v *vncStream) Read(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	for len(v.buffer) == 0 {
		event, err := v.connection.Next(v.ctx)
		if err != nil {
			return 0, err
		}
		if event.Type == "finished" {
			if event.Outcome.Message != "" {
				return 0, errors.New(event.Outcome.Message)
			}
			return 0, io.EOF
		}
		v.buffer = event.Data
	}
	written := copy(data, v.buffer)
	v.buffer = v.buffer[written:]
	return written, nil
}

func (v *vncStream) Write(data []byte) (int, error) {
	written := 0
	for len(data) != 0 {
		if err := v.ctx.Err(); err != nil {
			return written, err
		}
		size := min(len(data), 8192)
		bytes := make([]int, size)
		for index, value := range data[:size] {
			bytes[index] = int(value)
		}
		if err := v.sandbox.write(map[string]any{"type": "vnc_write", "id": v.connection.ID, "data": bytes}); err != nil {
			return written, err
		}
		written += size
		data = data[size:]
	}
	return written, nil
}

func (v *vncStream) Close() error {
	var err error
	v.close.Do(func() {
		v.cancel()
		v.sandbox.forget(v.connection.ID)
		err = v.sandbox.write(map[string]any{"type": "vnc_close", "id": v.connection.ID})
	})
	return err
}
