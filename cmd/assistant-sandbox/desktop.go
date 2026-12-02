package main

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
	"github.com/spf13/pflag"
)

//go:embed desktop.html
var desktopPage string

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
	guest, err := runtime.CreateDesktop(ctx, sandbox.Options{
		Engine: *engine, Directory: *dir, System: *system, MemoryMiB: bytes >> 20,
	}, stderr)
	if err != nil {
		return 1, err
	}
	defer func() { err = errors.Join(err, guest.Destroy()) }()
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
	mux.HandleFunc("GET "+base+"{$}", func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Cache-Control", "no-store")
		writer.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src blob:; connect-src 'self'; frame-ancestors 'none'")
		writer.Header().Set("Referrer-Policy", "no-referrer")
		writer.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(writer, desktopPage)
	})
	mux.HandleFunc("POST "+base+"frame", func(writer http.ResponseWriter, request *http.Request) {
		if request.Host != listener.Addr().String() || !strings.HasPrefix(request.Header.Get("Content-Type"), "application/json") {
			http.Error(writer, "invalid desktop request", http.StatusBadRequest)
			return
		}
		var events []sandbox.DesktopAction
		reader := http.MaxBytesReader(writer, request.Body, 64<<10)
		if err := json.NewDecoder(reader).Decode(&events); err != nil {
			http.Error(writer, "invalid desktop input", http.StatusBadRequest)
			return
		}
		png, err := guest.Frame(request.Context(), events...)
		if err != nil {
			http.Error(writer, err.Error(), http.StatusBadGateway)
			return
		}
		writer.Header().Set("Cache-Control", "no-store")
		writer.Header().Set("Content-Type", "image/png")
		_, _ = writer.Write(png)
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 35 * time.Second}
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
