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
	"strings"
	"time"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/internal/desktopview"
	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
	"github.com/spf13/pflag"
)

func runDesktop(ctx context.Context, args []string, stdout, stderr io.Writer) (code int, err error) {
	flags := pflag.NewFlagSet("assistant-sandbox desktop", pflag.ContinueOnError)
	flags.SetOutput(stderr)
	engine := flags.String("engine", "auto", "Guest engine: auto, uml, or qemu")
	dir := flags.String("dir", "", "Host directory to share with the guest")
	system := flags.String("disk", "", "Persistent system QCOW2")
	memory := flags.String("memory", "1g", "Guest memory")
	if err = flags.Parse(args); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return 0, nil
		}
		return 2, err
	}
	if flags.NArg() != 0 {
		return 2, errors.New("desktop does not accept positional arguments")
	}
	bytes, err := parseMemory(*memory)
	if err != nil {
		return 2, err
	}
	runtime, err := cliRuntime()
	if err != nil {
		return 1, err
	}
	guest, err := runtime.Create(ctx, sandbox.Options{
		Engine: *engine, Directory: *dir, System: *system, MemoryMiB: bytes >> 20,
	}, stderr)
	if err != nil {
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
	if _, err := fmt.Fprintf(stdout, "http://%s%s\n", listener.Addr().String(), base); err != nil {
		return 1, err
	}
	err = server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return 0, nil
	}
	return 1, err
}
