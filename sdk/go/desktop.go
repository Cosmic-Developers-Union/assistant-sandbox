package sandbox

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"time"
)

// Desktop owns a sandbox desktop and accepts pointer and keyboard input.
type Desktop struct {
	process *runner
	input   io.WriteCloser
	output  io.ReadCloser
	scanner *bufio.Scanner
	lock    sync.Mutex
	once    sync.Once
	waitErr error
	closed  bool
}

// Point describes a position in guest pixels.
type Point struct {
	X int `json:"x"`
	Y int `json:"y"`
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

// CreateDesktop boots a sandbox and waits until its display accepts input.
func (r Runtime) CreateDesktop(ctx context.Context, options Options, diagnostics io.Writer) (*Desktop, error) {
	options.Mode = ModeDesktop
	process, err := r.prepare(ctx, options)
	if err != nil {
		return nil, err
	}
	input, err := process.command.StdinPipe()
	if err != nil {
		process.cleanup()
		return nil, err
	}
	output, err := process.command.StdoutPipe()
	if err != nil {
		_ = input.Close()
		process.cleanup()
		return nil, err
	}
	process.command.Stderr = diagnostics
	if err := process.command.Start(); err != nil {
		_ = input.Close()
		_ = output.Close()
		process.cleanup()
		return nil, err
	}
	d := &Desktop{process: process, input: input, output: output, scanner: bufio.NewScanner(output)}
	d.scanner.Buffer(make([]byte, 16<<10), 8<<20)
	ready := make(chan error, 1)
	go func() {
		_, err := d.read("ready")
		ready <- err
	}()
	timer := time.NewTimer(startTimeout(options))
	defer timer.Stop()
	select {
	case err := <-ready:
		if err == nil {
			return d, nil
		}
		return nil, errors.Join(err, d.Destroy())
	case <-timer.C:
		_ = process.command.Process.Kill()
		<-ready
		return nil, errors.Join(errors.New("desktop did not become ready"), d.Destroy())
	case <-ctx.Done():
		_ = process.command.Process.Kill()
		<-ready
		return nil, errors.Join(ctx.Err(), d.Destroy())
	}
}

// Frame applies the supplied actions and returns the current screen as PNG.
func (d *Desktop) Frame(ctx context.Context, actions ...DesktopAction) ([]byte, error) {
	d.lock.Lock()
	defer d.lock.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.closed {
		return nil, errors.New("desktop is closed")
	}
	if len(actions) > 64 {
		return nil, errors.New("at most 64 desktop actions per frame are supported")
	}
	request := struct {
		Type    string          `json:"type"`
		Actions []DesktopAction `json:"actions,omitempty"`
	}{"desktop", actions}
	if err := json.NewEncoder(d.input).Encode(request); err != nil {
		return nil, err
	}
	return d.read("frame")
}

func (d *Desktop) read(expected string) ([]byte, error) {
	if !d.scanner.Scan() {
		return nil, errors.Join(io.ErrUnexpectedEOF, d.scanner.Err())
	}
	var reply struct {
		Type    string `json:"type"`
		PNG     []byte `json:"png"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(d.scanner.Bytes(), &reply); err != nil {
		return nil, err
	}
	if reply.Type == "error" {
		return nil, errors.New(reply.Message)
	}
	if reply.Type != expected {
		return nil, errors.New("unexpected desktop response")
	}
	return reply.PNG, nil
}

// Destroy shuts down the desktop and releases the sandbox.
func (d *Desktop) Destroy() error {
	d.once.Do(func() {
		d.lock.Lock()
		d.closed = true
		_ = d.input.Close()
		d.lock.Unlock()
		wait := make(chan error, 1)
		go func() {
			_, err := d.process.wait()
			wait <- err
		}()
		timer := time.NewTimer(6 * time.Second)
		defer timer.Stop()
		select {
		case d.waitErr = <-wait:
		case <-timer.C:
			_ = d.process.command.Process.Kill()
			d.waitErr = errors.Join(errors.New("desktop did not shut down"), <-wait)
		}
		_ = d.output.Close()
		d.process.cleanup()
	})
	return d.waitErr
}
