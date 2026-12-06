// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/internal/host"
	"github.com/spf13/cobra"
)

func newHostCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "serve", Short: "Start the local Host API", Args: cobra.NoArgs}
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return commandExit{code: 2, cause: err} })
	flags := cmd.Flags()
	port := flags.Uint16("port", 0, "Loopback port for the sandbox host API")
	cmd.RunE = withExitCode(func(cmd *cobra.Command, args []string) (code int, err error) {
		ctx := cmd.Context()
		stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
		runtime, err := cliRuntime(ctx, stderr)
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
	})
	return cmd
}
