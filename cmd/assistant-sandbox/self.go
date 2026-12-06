// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf16"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/internal/installer"
	"github.com/spf13/cobra"
)

func newSelfCommand() *cobra.Command {
	parent := &cobra.Command{Use: "self", Short: "Manage the standalone CLI"}
	cmd := &cobra.Command{Use: "update", Short: "Update the standalone CLI", Args: cobra.NoArgs}
	flags := cmd.Flags()
	requested := flags.String("version", "", "install a specific GitHub release tag")
	assets := flags.String("asset-dir", "", "use a local directory containing release assets and SHA256SUMS")
	cmd.MarkFlagsMutuallyExclusive("version", "asset-dir")
	cmd.RunE = withExitCode(func(cmd *cobra.Command, args []string) (int, error) {
		ctx := cmd.Context()
		stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
		installDir, err := standaloneInstallDir()
		if err != nil {
			return 1, err
		}
		if *assets != "" {
			*assets, err = filepath.Abs(*assets)
			if err != nil {
				return 1, err
			}
		}
		if runtime.GOOS == "windows" {
			if err := startWindowsUpdate(installDir, *requested, *assets, stdout, stderr); err != nil {
				return 1, err
			}
			_, _ = fmt.Fprintln(stdout, "The installer will replace the executable after this process exits. Wait for its result before reopening Assistant Sandbox.")
			return 0, nil
		}
		scriptArgs := []string{"-s", "--"}
		if *requested != "" {
			scriptArgs = append(scriptArgs, "--version", *requested)
		}
		if *assets != "" {
			scriptArgs = append(scriptArgs, "--asset-dir", *assets)
		}
		installerProcess := exec.CommandContext(ctx, "/bin/sh", scriptArgs...) //nolint:gosec // Fixed interpreter and bundled script, values are positional arguments.
		installerProcess.Env = append(installerProcess.Environ(), "ASSISTANT_SANDBOX_INSTALL_DIR="+installDir, "ASSISTANT_SANDBOX_NO_MODIFY_PATH=1")
		installerProcess.Stdin = strings.NewReader(installer.Linux)
		installerProcess.Stdout, installerProcess.Stderr = stdout, stderr
		if err := installerProcess.Run(); err != nil {
			return 1, fmt.Errorf("self update: %w", err)
		}
		return 0, nil
	})
	parent.AddCommand(cmd)
	return parent
}

func standaloneInstallDir() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return "", err
	}
	name := "assistant-sandbox"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	directory := filepath.Dir(executable)
	marker, err := os.ReadFile(filepath.Join(directory, ".assistant-sandbox-install")) //nolint:gosec // Marker alongside the running executable.
	if err != nil || strings.TrimSpace(string(marker)) != "assistant-sandbox standalone v1" || filepath.Base(executable) != name {
		return "", errors.New("self update requires a standalone installer-managed copy; rerun the installer, or update through your package manager or GitHub Releases")
	}
	return directory, nil
}

func startWindowsUpdate(installDir, requested, assets string, stdout, stderr io.Writer) error {
	systemRoot := os.Getenv("SystemRoot")
	if !filepath.IsAbs(systemRoot) {
		return errors.New("self update requires a valid Windows SystemRoot")
	}
	powershell := filepath.Join(systemRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	// The installed executable remains locked until this process exits. The helper
	// waits on this process handle before invoking the same installer as a fresh install.
	script := fmt.Sprintf(`$ErrorActionPreference = 'Stop'
$parent = Get-Process -Id %d -ErrorAction SilentlyContinue
if ($parent -and -not $parent.WaitForExit(30000)) { throw 'Close Assistant Sandbox and rerun the installer.' }
$options = @{}
if ($env:ASB_UPDATE_VERSION) { $options.Version = $env:ASB_UPDATE_VERSION }
if ($env:ASB_UPDATE_ASSETS) { $options.AssetDirectory = $env:ASB_UPDATE_ASSETS }
& {
%s
} @options`, os.Getpid(), installer.Windows)
	units := utf16.Encode([]rune(script))
	encoded := make([]byte, 2*len(units))
	for i, unit := range units {
		binary.LittleEndian.PutUint16(encoded[2*i:], unit)
	}
	cmd := exec.Command(powershell, "-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(encoded)) //nolint:gosec // Windows PowerShell runs only the embedded installer.
	cmd.Env = append(cmd.Environ(), "ASSISTANT_SANDBOX_INSTALL_DIR="+installDir, "ASSISTANT_SANDBOX_NO_MODIFY_PATH=1",
		"ASB_UPDATE_VERSION="+requested, "ASB_UPDATE_ASSETS="+assets)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start Windows update: %w", err)
	}
	return cmd.Process.Release()
}
