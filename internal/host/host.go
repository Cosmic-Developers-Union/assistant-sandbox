// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package host manages local sandbox resources independently of client connections.
package host

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
)

type Host struct {
	ctx     context.Context
	cancel  context.CancelFunc
	runtime sandbox.Runtime
	log     io.Writer
	mu      sync.Mutex
	guests  map[string]*guest
	views   map[string]*guest
}

type guest struct {
	vm        *sandbox.Sandbox
	createdAt time.Time
	view      string
	mu        sync.Mutex
	shells    map[uint64]*sandbox.ShellSession
	runs      map[uint64]*execution
	order     []uint64
}

type resource struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	Shells    []uint64  `json:"shells,omitempty"`
}

func New(ctx context.Context, runtime sandbox.Runtime, diagnostics io.Writer) *Host {
	ctx, cancel := context.WithCancel(ctx)
	return &Host{ctx: ctx, cancel: cancel, runtime: runtime, log: diagnostics, guests: make(map[string]*guest), views: make(map[string]*guest)}
}

// Close shuts down the host and releases every sandbox it owns.
func (h *Host) Close() error {
	h.cancel()
	h.mu.Lock()
	guests := h.guests
	h.guests = make(map[string]*guest)
	clear(h.views)
	h.mu.Unlock()
	var result error
	for _, guest := range guests {
		result = errors.Join(result, guest.vm.Destroy())
	}
	return result
}

func (h *Host) Handler(token string) http.Handler {
	mux := http.NewServeMux()
	const sandboxes = "/v1/sandboxes"
	const item = sandboxes + "/{sandbox}"
	mux.HandleFunc("POST "+sandboxes, h.create)
	mux.HandleFunc("GET "+sandboxes, h.list)
	mux.HandleFunc("GET "+item, h.withGuest(guestInfo))
	mux.HandleFunc("DELETE "+item, h.destroy)
	mux.HandleFunc("POST "+item+"/shells", h.withGuest(openShell))
	mux.HandleFunc("DELETE "+item+"/shells/{shell}", h.withGuest(closeShell))
	mux.HandleFunc("POST "+item+"/shells/{shell}/runs", h.withGuest(startRun))
	mux.HandleFunc("POST "+item+"/runs", h.withGuest(startRun))
	mux.HandleFunc("GET "+item+"/runs/{run}/events", h.withGuest(runEvents))
	mux.HandleFunc("POST "+item+"/runs/{run}/cancel", h.withGuest(cancelRun))
	mux.HandleFunc("POST "+item+"/desktop/view", h.openView)
	mux.HandleFunc("POST "+item+"/desktop/frames", h.withGuest(desktopFrame))
	mux.HandleFunc("GET "+item+"/desktop/vnc", h.withGuest(desktopVNC))
	protected := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bearer, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == "" || !found || subtle.ConstantTimeCompare([]byte(bearer), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			fail(w, http.StatusUnauthorized, errors.New("a host bearer token is required"))
			return
		}
		mux.ServeHTTP(w, r)
	})
	router := http.NewServeMux()
	router.Handle("/v1/desktop/{ticket}/", http.HandlerFunc(h.view))
	router.Handle("/", protected)
	return router
}

func (h *Host) withGuest(handle func(*guest, http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		guest := h.guests[r.PathValue("sandbox")]
		h.mu.Unlock()
		if guest == nil {
			fail(w, http.StatusNotFound, errors.New("sandbox not found"))
			return
		}
		handle(guest, w, r)
	}
}

func (h *Host) create(w http.ResponseWriter, r *http.Request) {
	options, err := decode[sandbox.Options](w, r)
	if err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	// Creation has its own lifecycle. Request cancellation does not stop a
	// sandbox after the caller receives its opaque ID.
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		fail(w, http.StatusInternalServerError, err)
		return
	}
	vm, err := h.runtime.Create(h.ctx, options, h.log)
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	entry := &guest{vm: vm, createdAt: time.Now().UTC(), shells: make(map[uint64]*sandbox.ShellSession), runs: make(map[uint64]*execution)}
	id := hex.EncodeToString(token[:])
	h.mu.Lock()
	if h.ctx.Err() != nil || r.Context().Err() != nil {
		h.mu.Unlock()
		_ = vm.Destroy()
		return
	}
	h.guests[id] = entry
	h.mu.Unlock()
	w.Header().Set("Location", "/v1/sandboxes/"+id)
	writeJSON(w, http.StatusCreated, entry.info(id))
}

func (h *Host) list(w http.ResponseWriter, _ *http.Request) {
	h.mu.Lock()
	items := make([]resource, 0, len(h.guests))
	for id, entry := range h.guests {
		items = append(items, entry.info(id))
	}
	h.mu.Unlock()
	slices.SortFunc(items, func(a, b resource) int { return strings.Compare(a.ID, b.ID) })
	writeJSON(w, http.StatusOK, items)
}

func (h *Host) destroy(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("sandbox")
	h.mu.Lock()
	entry := h.guests[id]
	delete(h.guests, id)
	if entry != nil {
		delete(h.views, entry.view)
	}
	h.mu.Unlock()
	if entry != nil {
		if err := entry.vm.Destroy(); err != nil {
			fail(w, http.StatusBadGateway, err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (g *guest) info(id string) resource {
	item := resource{ID: id, CreatedAt: g.createdAt}
	g.mu.Lock()
	defer g.mu.Unlock()
	for id := range g.shells {
		item.Shells = append(item.Shells, id)
	}
	slices.Sort(item.Shells)
	return item
}

func guestInfo(g *guest, w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, g.info(r.PathValue("sandbox")))
}

func openShell(g *guest, w http.ResponseWriter, r *http.Request) {
	shell, err := g.vm.OpenShell(r.Context())
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	if r.Context().Err() != nil {
		_ = shell.Close(context.Background())
		return
	}
	g.mu.Lock()
	g.shells[shell.ID] = shell
	g.mu.Unlock()
	writeJSON(w, http.StatusCreated, map[string]uint64{"id": shell.ID})
}

func closeShell(g *guest, w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseUint(r.PathValue("shell"), 10, 64)
	g.mu.Lock()
	shell := g.shells[id]
	g.mu.Unlock()
	if shell != nil {
		if err := shell.Close(r.Context()); err != nil {
			fail(w, http.StatusBadGateway, err)
			return
		}
		g.mu.Lock()
		delete(g.shells, id)
		g.mu.Unlock()
	}
	w.WriteHeader(http.StatusNoContent)
}

func decode[T any](w http.ResponseWriter, r *http.Request) (T, error) {
	var value T
	reader := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10))
	reader.DisallowUnknownFields()
	if err := reader.Decode(&value); err != nil {
		return value, err
	}
	if err := reader.Decode(new(any)); err != io.EOF {
		return value, errors.New("expected one JSON value")
	}
	return value, nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func fail(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}
