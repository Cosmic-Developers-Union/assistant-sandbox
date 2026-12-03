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
	process   *runner
	stdin     io.WriteCloser
	send      sync.Mutex
	encoder   *json.Encoder
	active    sync.Mutex
	next      uint64
	jobs      map[uint64]*Execution
	calls     map[uint64]*Execution
	closed    error
	stopped   chan struct{}
	waitErr   error
	closeOnce sync.Once
}

type Execution struct {
	ID     uint64
	mu     sync.Mutex
	events []Event
	wake   chan struct{}
	exited bool
}

// Session is the historical name of a running Sandbox.
type Session = Sandbox

// Open is an alias for Create.
func (r Runtime) Open(ctx context.Context, options Options, diagnostics io.Writer) (*Sandbox, error) {
	return r.Create(ctx, options, diagnostics)
}

// Create boots a sandbox and waits for its command channel.
func (r Runtime) Create(ctx context.Context, options Options, diagnostics io.Writer) (*Sandbox, error) {
	options.Mode = ModeExec
	process, err := r.prepare(ctx, options)
	if err != nil {
		return nil, err
	}
	in, err := process.command.StdinPipe()
	if err != nil {
		process.cleanup()
		return nil, err
	}
	out, err := process.command.StdoutPipe()
	if err != nil {
		_ = in.Close()
		process.cleanup()
		return nil, err
	}
	process.command.Stderr = diagnostics
	if err := process.command.Start(); err != nil {
		_ = in.Close()
		_ = out.Close()
		process.cleanup()
		return nil, err
	}
	s := &Session{
		process: process, stdin: in, encoder: json.NewEncoder(in),
		jobs: make(map[uint64]*Execution), calls: make(map[uint64]*Execution), stopped: make(chan struct{}),
	}
	ready := make(chan error, 1)
	go s.read(out, ready)
	timer := time.NewTimer(startTimeout(options))
	defer timer.Stop()
	select {
	case err := <-ready:
		if err == nil {
			return s, nil
		}
		_ = s.Close()
		return nil, err
	case <-timer.C:
		_ = s.Close()
		return nil, errors.New("sandbox did not become ready")
	case <-ctx.Done():
		_ = s.Close()
		return nil, ctx.Err()
	}
}

func (s *Sandbox) Exec(script string, options ExecOptions) (*Execution, error) {
	return s.execute(0, script, options)
}

func (s *Sandbox) execute(session uint64, script string, options ExecOptions) (*Execution, error) {
	limit := 64 << 10
	if options.OutputLimit != nil {
		limit = *options.OutputLimit
	}
	if len(script) > maxScript || limit < 0 || limit > maxOutput || options.Timeout < 0 {
		return nil, errors.New("invalid script, output limit or timeout")
	}
	s.active.Lock()
	if s.closed != nil {
		err := s.closed
		s.active.Unlock()
		return nil, err
	}
	if len(s.jobs) >= MaxExecutions {
		s.active.Unlock()
		return nil, errors.New("sandbox command concurrency limit reached")
	}
	s.next++
	execution := &Execution{ID: s.next, wake: make(chan struct{}, 1)}
	s.jobs[execution.ID] = execution
	s.active.Unlock()
	var timeout any
	if options.Timeout > 0 {
		timeout = max(options.Timeout.Milliseconds(), 1)
	}
	request := map[string]any{
		"type": "exec", "id": execution.ID, "script": script,
		"timeout_ms": timeout, "output_limit": limit,
	}
	if session != 0 {
		request["type"] = "shell_run"
		request["session"] = session
	}
	if err := s.write(request); err != nil {
		s.active.Lock()
		delete(s.jobs, execution.ID)
		s.active.Unlock()
		return nil, err
	}
	return execution, nil
}

func (s *Sandbox) Cancel(id uint64) error {
	return s.write(map[string]any{"type": "cancel", "id": id})
}

func (s *Sandbox) write(request any) error {
	s.send.Lock()
	defer s.send.Unlock()
	return s.encoder.Encode(request)
}

func (s *Sandbox) Close() error { return s.Destroy() }

// Destroy shuts down the guest and releases its temporary runtime.
func (s *Sandbox) Destroy() error {
	s.closeOnce.Do(func() { _ = s.stdin.Close() })
	timer := time.NewTimer(6 * time.Second)
	defer timer.Stop()
	select {
	case <-s.stopped:
		return s.waitErr
	case <-timer.C:
		_ = s.process.command.Process.Kill()
		<-s.stopped
		return errors.New("sandbox did not shut down")
	}
}

func (s *Sandbox) read(output io.ReadCloser, ready chan<- error) {
	defer close(s.stopped)
	defer s.process.cleanup()
	scanner := bufio.NewScanner(output)
	scanner.Buffer(make([]byte, 16<<10), maxFrame)
	var handshake struct {
		Type    string `json:"type"`
		Version int    `json:"version"`
	}
	if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &handshake) != nil || handshake.Type != "ready" || handshake.Version != ProtocolVersion {
		_ = s.stdin.Close()
		_ = output.Close()
		_, s.waitErr = s.process.wait()
		ready <- errors.Join(errors.New("sandbox SDK did not become ready"), s.waitErr)
		return
	}
	ready <- nil
	for scanner.Scan() {
		var event struct {
			Event
			ID uint64 `json:"id"`
		}
		if json.Unmarshal(scanner.Bytes(), &event) != nil || (event.Type != "output" && event.Type != "finished" && event.Type != "reply") {
			break
		}
		s.active.Lock()
		if found := s.jobs[event.ID]; found != nil {
			found.push(event.Event)
			if event.Type == "finished" {
				delete(s.jobs, event.ID)
			}
		} else if found := s.calls[event.ID]; found != nil {
			found.push(event.Event)
			if event.Type != "output" {
				delete(s.calls, event.ID)
			}
		}
		s.active.Unlock()
	}
	_ = s.stdin.Close()
	_ = output.Close()
	code, err := s.process.wait()
	if err == nil && code != 0 {
		err = errors.New("sandbox runtime exited unsuccessfully")
	}
	s.waitErr = err
	s.active.Lock()
	defer s.active.Unlock()
	s.closed = errors.Join(errors.New("sandbox event stream closed"), scanner.Err(), err)
	for _, entries := range []map[uint64]*Execution{s.jobs, s.calls} {
		for _, execution := range entries {
			execution.push(Event{Type: "finished", Outcome: Outcome{Type: "failed", Message: s.closed.Error()}})
		}
		clear(entries)
	}
}

func (e *Execution) push(event Event) {
	e.mu.Lock()
	e.events = append(e.events, event)
	e.exited = event.Type == "finished" || event.Type == "reply"
	e.mu.Unlock()
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// Next returns the next output chunk or terminal status of this command.
func (e *Execution) Next(ctx context.Context) (Event, error) {
	for {
		e.mu.Lock()
		if len(e.events) != 0 {
			event := e.events[0]
			e.events[0] = Event{}
			e.events = e.events[1:]
			e.mu.Unlock()
			return event, nil
		}
		exited := e.exited
		e.mu.Unlock()
		if exited {
			return Event{}, io.EOF
		}
		select {
		case <-e.wake:
		case <-ctx.Done():
			return Event{}, ctx.Err()
		}
	}
}
