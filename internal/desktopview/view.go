// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package desktopview serves the browser client for a sandbox display.
package desktopview

import (
	"context"
	"embed"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/internal/vncbridge"
	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
)

//go:embed desktop.html viewer/novnc.js viewer/LICENSE.txt
var assets embed.FS

func Handler(open func(context.Context) (*sandbox.Desktop, error)) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self' 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; connect-src 'self' ws://"+request.Host+"; frame-ancestors 'none'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		page, _ := assets.ReadFile("desktop.html")
		_, _ = w.Write(page)
	})
	mux.Handle("GET /viewer/", http.FileServerFS(assets))
	mux.HandleFunc("GET /vnc", func(w http.ResponseWriter, request *http.Request) {
		display, err := open(request.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer display.Close()
		remote, err := display.OpenVNC(request.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		vncbridge.Serve(w, request, remote)
	})
	mux.HandleFunc("POST /frame", func(w http.ResponseWriter, request *http.Request) {
		if !strings.HasPrefix(request.Header.Get("Content-Type"), "application/json") {
			http.Error(w, "expected JSON desktop actions", http.StatusBadRequest)
			return
		}
		var actions []sandbox.DesktopAction
		reader := http.MaxBytesReader(w, request.Body, 64<<10)
		if err := json.NewDecoder(reader).Decode(&actions); err != nil {
			http.Error(w, "invalid desktop input", http.StatusBadRequest)
			return
		}
		display, err := open(request.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer display.Close()
		png, err := display.Frame(request.Context(), actions...)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(png) //nolint:gosec // The guest response is served as PNG with sniffing disabled.
	})
	return mux
}
