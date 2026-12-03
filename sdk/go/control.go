package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"io"
)

func (s *Sandbox) request(action string, fields map[string]any) (*Execution, error) {
	s.active.Lock()
	if s.closed != nil {
		err := s.closed
		s.active.Unlock()
		return nil, err
	}
	s.next++
	reply := &Execution{ID: s.next, wake: make(chan struct{}, 1)}
	s.calls[reply.ID] = reply
	s.active.Unlock()
	fields["type"], fields["id"] = action, reply.ID
	if err := s.write(fields); err != nil {
		s.forget(reply.ID)
		return nil, err
	}
	return reply, nil
}

func (s *Sandbox) forget(id uint64) {
	s.active.Lock()
	delete(s.calls, id)
	s.active.Unlock()
}

func (s *Sandbox) call(ctx context.Context, action string, fields map[string]any, result any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	reply, err := s.request(action, fields)
	if err != nil {
		return err
	}
	defer s.forget(reply.ID)
	event, err := reply.Next(ctx)
	if err != nil {
		if action == "shell_open" {
			// The guest assigns the open request ID to the new shell.
			_ = s.write(map[string]any{"type": "shell_close", "id": 0, "session": reply.ID})
		}
		return err
	}
	if event.Error != "" {
		return errors.New(event.Error)
	}
	if event.Type != "reply" {
		if event.Outcome.Message != "" {
			return errors.New(event.Outcome.Message)
		}
		return io.ErrUnexpectedEOF
	}
	if result != nil {
		return json.Unmarshal(event.Value, result)
	}
	return nil
}
