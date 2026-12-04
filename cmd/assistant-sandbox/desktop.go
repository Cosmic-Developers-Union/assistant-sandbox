// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/internal/desktopview"
	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
)

func runDesktop(ctx context.Context, runtime sandbox.Runtime, options sandbox.Options, open bool, stdout, stderr io.Writer) (code int, err error) {
	lifetime, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stopBoot := context.AfterFunc(ctx, cancel)
	guest, err := runtime.Create(lifetime, options, stderr)
	stopBoot()
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil
		}
		return 1, err
	}
	defer func() { err = errors.Join(err, guest.Destroy()) }()
	display, err := guest.Desktop(ctx)
	if err != nil {
		return 1, err
	}
	display.Close()
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return 1, err
	}
	base := "/" + hex.EncodeToString(token[:]) + "/"
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 1, err
	}
	defer func() { _ = listener.Close() }()
	mux := http.NewServeMux()
	mux.Handle(base, http.StripPrefix(strings.TrimSuffix(base, "/"), desktopview.Handler(guest.Desktop)))
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Host != listener.Addr().String() {
				http.Error(w, "invalid desktop host", http.StatusBadRequest)
				return
			}
			mux.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      35 * time.Second,
	}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	if err := showDesktopURL("http://"+listener.Addr().String()+base, open, stdout, stderr); err != nil {
		return 1, err
	}
	err = server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return 0, nil
	}
	return 1, err
}

func showDesktopURL(address string, open bool, stdout, stderr io.Writer) error {
	if _, err := fmt.Fprintln(stdout, address); err != nil || !open {
		return err
	}
	if err := openBrowser(address); err != nil {
		_, _ = fmt.Fprintf(stderr, "assistant-sandbox: could not open the browser: %v\n", err)
	}
	return nil
}

func openBrowser(address string) error {
	parsed, err := url.Parse(address)
	if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return errors.New("invalid desktop URL")
	}
	var program string
	var arguments []string
	switch runtime.GOOS {
	case "windows":
		program = "rundll32.exe"
		arguments = append(arguments, "url.dll,FileProtocolHandler")
	case "darwin":
		program = "open"
	default:
		program = "xdg-open"
	}
	//nolint:gosec // The OS opener receives a validated HTTP(S) URL as one argument.
	command := exec.Command(program, append(arguments, parsed.String())...)
	if err := command.Start(); err != nil {
		return err
	}
	go func() { _ = command.Wait() }()
	return nil
}
