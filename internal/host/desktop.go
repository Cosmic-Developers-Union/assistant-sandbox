// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package host

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/internal/desktopview"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/internal/vncbridge"
	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
)

// A viewer URL grants access only to the display of its sandbox.
func (h *Host) openView(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("sandbox")
	h.mu.Lock()
	entry := h.guests[id]
	h.mu.Unlock()
	if entry == nil {
		fail(w, http.StatusNotFound, errors.New("sandbox not found"))
		return
	}
	display, err := entry.vm.Desktop(r.Context())
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	display.Close()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.guests[id] != entry {
		fail(w, http.StatusNotFound, errors.New("sandbox not found"))
		return
	}
	if entry.view == "" {
		var token [32]byte
		if _, err := rand.Read(token[:]); err != nil {
			fail(w, http.StatusInternalServerError, err)
			return
		}
		entry.view = hex.EncodeToString(token[:])
		h.views[entry.view] = entry
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": "/v1/desktop/" + entry.view + "/"})
}

func (h *Host) view(w http.ResponseWriter, r *http.Request) {
	ticket := r.PathValue("ticket")
	h.mu.Lock()
	entry := h.views[ticket]
	h.mu.Unlock()
	if entry == nil {
		http.NotFound(w, r)
		return
	}
	handler := desktopview.Handler(entry.vm.Desktop)
	http.StripPrefix("/v1/desktop/"+ticket, handler).ServeHTTP(w, r)
}

func desktopFrame(g *guest, w http.ResponseWriter, r *http.Request) {
	actions, err := decode[[]sandbox.DesktopAction](w, r)
	if err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	display, err := g.vm.Desktop(r.Context())
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	defer display.Close()
	frame, err := display.Frame(r.Context(), actions...)
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(frame) //nolint:gosec // The guest response is served as PNG with sniffing disabled.
}

func desktopVNC(g *guest, w http.ResponseWriter, r *http.Request) {
	display, err := g.vm.Desktop(r.Context())
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	defer display.Close()
	stream, err := display.OpenVNC(r.Context())
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	vncbridge.Serve(w, r, stream)
}
