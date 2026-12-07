// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"

	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
	"github.com/spf13/cobra"
)

const qemuEngineAsset = "assistant-sandbox-engine-qemu-windows-amd64.tar.gz"

var qemuEngineDigest string

func newEnginesCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "engines", Short: "Manage sandbox engines"}
	cmd.AddCommand(&cobra.Command{
		Use: "pull qemu", Short: "Download and prepare the QEMU engine", Args: cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		ValidArgs: []string{"qemu"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if runtime.GOOS != "windows" {
				return errors.New("on this host, install QEMU with your system package manager")
			}
			engine, err := cliEngine(cmd.Context(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if engine == "" {
				_, err = fmt.Fprintln(cmd.OutOrStdout(), os.Getenv("ASSISTANT_SANDBOX_QEMU"))
				return err
			}
			_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "Preparing the QEMU engine cache...")
			if err := sandbox.PrepareQEMU("", engine); err != nil {
				return fmt.Errorf("prepare QEMU engine: %w", err)
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), engine)
			return err
		},
	})
	return cmd
}

func cliEngine(ctx context.Context, stderr io.Writer) (string, error) {
	if runtime.GOOS != "windows" || os.Getenv("ASSISTANT_SANDBOX_QEMU") != "" {
		return "", nil
	}
	if path := os.Getenv("ASSISTANT_SANDBOX_QEMU_ENGINE"); path != "" {
		return filepath.Abs(path)
	}
	if !validSHA256(qemuEngineDigest) {
		return "", errors.New("set ASSISTANT_SANDBOX_QEMU_ENGINE to a QEMU engine archive")
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	destination := filepath.Join(cache, "assistant-sandbox", "engines", "qemu", qemuEngineDigest+".tar.gz")
	if found, err := regularBundle(destination); err != nil || found {
		return destination, err
	}
	executable, err := cliExecutable()
	if err != nil {
		return "", err
	}
	directory := filepath.Dir(executable)
	local := filepath.Join(directory, qemuEngineAsset)
	found, err := regularBundle(local)
	if err != nil {
		return "", err
	}
	var source string
	if !found {
		local = ""
		source, err = bundleReleaseURL(directory, version, qemuEngineAsset)
		if err != nil {
			return "", fmt.Errorf("locate QEMU engine: %w", err)
		}
	}
	if err := ensureAsset(ctx, source, local, qemuEngineDigest, destination, "QEMU engine", stderr); err != nil {
		return "", fmt.Errorf("prepare QEMU engine: %w", err)
	}
	return destination, nil
}
