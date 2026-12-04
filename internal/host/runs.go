// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package host

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
)

const retainedRuns = 64

type command struct {
	Script      string  `json:"script"`
	TimeoutMS   *uint64 `json:"timeout_ms,omitempty"`
	OutputLimit *int    `json:"output_limit,omitempty"`
}

type execution struct {
	mu     sync.Mutex
	events []sandbox.Event
	change chan struct{}
	done   bool
}

func startRun(g *guest, w http.ResponseWriter, r *http.Request) {
	command, err := decode[command](w, r)
	if err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	options := sandbox.ExecOptions{OutputLimit: command.OutputLimit}
	if command.TimeoutMS != nil {
		if *command.TimeoutMS == 0 || *command.TimeoutMS > uint64((1<<63-1)/time.Millisecond) {
			fail(w, http.StatusBadRequest, errors.New("invalid timeout_ms"))
			return
		}
		options.Timeout = time.Duration(*command.TimeoutMS) * time.Millisecond
	}
	var run *sandbox.Execution
	if session := r.PathValue("shell"); session != "" {
		id, _ := strconv.ParseUint(session, 10, 64)
		g.mu.Lock()
		shell := g.shells[id]
		g.mu.Unlock()
		if shell == nil {
			fail(w, http.StatusNotFound, errors.New("shell session not found"))
			return
		}
		run, err = shell.Run(command.Script, options)
	} else {
		run, err = g.vm.Exec(command.Script, options)
	}
	if err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	history := &execution{change: make(chan struct{})}
	g.mu.Lock()
	g.runs[run.ID] = history
	g.order = append(g.order, run.ID)
	if len(g.order) > retainedRuns {
		for index, id := range g.order {
			candidate := g.runs[id]
			candidate.mu.Lock()
			done := candidate.done
			candidate.mu.Unlock()
			if done {
				delete(g.runs, id)
				g.order = slices.Delete(g.order, index, index+1)
				break
			}
		}
	}
	g.mu.Unlock()
	go history.collect(run)
	writeJSON(w, http.StatusAccepted, map[string]uint64{"id": run.ID})
}

func (e *execution) collect(run *sandbox.Execution) {
	for {
		event, err := run.Next(context.Background())
		e.mu.Lock()
		if err == nil {
			e.events = append(e.events, event)
		}
		e.done = err != nil || event.Type == "finished"
		close(e.change)
		e.change = make(chan struct{})
		done := e.done
		e.mu.Unlock()
		if done {
			return
		}
	}
}

func runEvents(g *guest, w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseUint(r.PathValue("run"), 10, 64)
	g.mu.Lock()
	run := g.runs[id]
	g.mu.Unlock()
	if run == nil {
		fail(w, http.StatusNotFound, errors.New("execution not found"))
		return
	}
	cursor := 0
	if value := r.URL.Query().Get("after"); value != "" {
		var err error
		cursor, err = strconv.Atoi(value)
		if err != nil || cursor < 0 {
			fail(w, http.StatusBadRequest, errors.New("after must be a nonnegative sequence number"))
			return
		}
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	flush := http.NewResponseController(w)
	if err := flush.Flush(); err != nil {
		return
	}
	writer := json.NewEncoder(w)
	for {
		run.mu.Lock()
		if cursor < len(run.events) {
			event := run.events[cursor]
			run.mu.Unlock()
			cursor++
			if err := writer.Encode(struct {
				Sequence int `json:"sequence"`
				sandbox.Event
			}{cursor, event}); err != nil {
				return
			}
			if err := flush.Flush(); err != nil {
				return
			}
			continue
		}
		done, change := run.done, run.change
		run.mu.Unlock()
		if done {
			return
		}
		select {
		case <-change:
		case <-r.Context().Done():
			return
		}
	}
}

func cancelRun(g *guest, w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseUint(r.PathValue("run"), 10, 64)
	g.mu.Lock()
	run := g.runs[id]
	g.mu.Unlock()
	if run == nil {
		fail(w, http.StatusNotFound, errors.New("execution not found"))
		return
	}
	if err := g.vm.Cancel(id); err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
