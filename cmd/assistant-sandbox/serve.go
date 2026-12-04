// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/internal/host"
	"github.com/spf13/pflag"
)

func runHost(ctx context.Context, args []string, stdout, stderr io.Writer) (code int, err error) {
	flags := pflag.NewFlagSet("assistant-sandbox serve", pflag.ContinueOnError)
	flags.SetOutput(stderr)
	port := flags.Uint16("port", 0, "Loopback port for the sandbox host API")
	if err = flags.Parse(args); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return 0, nil
		}
		return 2, err
	}
	if flags.NArg() != 0 {
		return 2, errors.New("serve does not accept positional arguments")
	}
	runtime, err := cliRuntime()
	if err != nil {
		return 1, err
	}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return 1, err
	}
	token := hex.EncodeToString(key[:])
	listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(*port))))
	if err != nil {
		return 1, err
	}
	defer func() { _ = listener.Close() }()
	controller := host.New(ctx, runtime, stderr)
	defer func() { err = errors.Join(err, controller.Close()) }()
	handler := controller.Handler(token)
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Host != listener.Addr().String() {
				http.Error(w, "incorrect host", http.StatusBadRequest)
				return
			}
			handler.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
	}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	if err := json.NewEncoder(stdout).Encode(map[string]string{
		"url":   "http://" + listener.Addr().String(),
		"token": token,
	}); err != nil {
		return 1, err
	}
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return 1, err
	}
	return 0, nil
}
