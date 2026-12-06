// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
	"github.com/spf13/pflag"
)

func runDoctor(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	flags := pflag.NewFlagSet("assistant-sandbox doctor", pflag.ContinueOnError)
	flags.SetOutput(stdout)
	dir := flags.String("dir", "", "check a host workspace by mounting it read-only")
	engine := flags.String("engine", "auto", "guest engine: auto, uml, or qemu")
	memory := flags.String("memory", "4g", "guest memory (256m..16g)")
	debug := flags.Bool("debug", false, "include backend startup diagnostics")
	help := flags.BoolP("help", "h", false, "show options")
	if err := flags.Parse(args); err != nil {
		return 1, err
	}
	if *help {
		_, _ = fmt.Fprintln(stdout, "Usage: assistant-sandbox doctor [options]")
		flags.PrintDefaults()
		return 0, nil
	}
	if flags.NArg() != 0 {
		return 1, fmt.Errorf("doctor does not take positional arguments: %v", flags.Args())
	}
	memoryBytes, err := parseMemory(*memory)
	if err != nil {
		return 1, err
	}
	selected, err := doctorEngine(*engine)
	if err != nil {
		return 1, err
	}
	_, _ = fmt.Fprintf(stdout, "[ok] Host: %s/%s, assistant-sandbox %s, engine %s, memory %s\n",
		runtime.GOOS, runtime.GOARCH, version, selected, *memory)
	if selected == "qemu" {
		if override := os.Getenv("ASSISTANT_SANDBOX_QEMU"); override != "" {
			if err := checkDoctorFile(override); err != nil {
				return 1, fmt.Errorf("QEMU: set ASSISTANT_SANDBOX_QEMU to a valid executable or unset it: %w", err)
			}
		} else if runtime.GOOS == "linux" {
			if _, err := exec.LookPath("qemu-system-x86_64"); err != nil {
				return 1, fmt.Errorf("QEMU: install qemu-system-x86_64 or use --engine uml: %w", err)
			}
		}
	}
	r, err := cliRuntime()
	if err == nil {
		err = checkDoctorFile(r.Bundle)
	}
	if err != nil {
		return 1, fmt.Errorf("bundle: use the complete release executable or fix ASSISTANT_SANDBOX_BUNDLE: %w", err)
	}
	_, _ = fmt.Fprintf(stdout, "[ok] Bundle file readable: %s\n", r.Bundle)
	if err := checkDoctorTemp(); err != nil {
		return 1, fmt.Errorf("temporary directory: use a writable local TEMP (Windows) or TMPDIR (Linux): %w", err)
	}
	_, _ = fmt.Fprintf(stdout, "[ok] Temporary directory writable: %s\n", os.TempDir())
	workspace := *dir
	if workspace != "" {
		workspace, err = checkDoctorWorkspace(workspace)
		if err != nil {
			return 1, fmt.Errorf("workspace: pass an existing, readable directory to --dir: %w", err)
		}
		_, _ = fmt.Fprintf(stdout, "[ok] Host workspace readable: %s (guest mount is read-only)\n", workspace)
	}
	_, _ = fmt.Fprintln(stdout, "Checking guest startup and Bash execution...")
	var output sync.Mutex
	guest, err := r.Create(ctx, sandbox.Options{
		Engine: selected, Directory: workspace, ReadOnly: workspace != "",
		MemoryMiB: memoryBytes >> 20, Debug: *debug,
	}, lockedWriter{mu: &output, writer: stderr})
	if err != nil {
		return 1, fmt.Errorf("guest startup (%s): check the release bundle and available memory; try doctor --memory 768m --debug: %w", selected, err)
	}
	_, _ = fmt.Fprintln(stdout, "[ok] Guest startup: command channel ready")
	probeErr := doctorGuest(ctx, guest, stderr, &output)
	closeErr := guest.Close()
	if probeErr != nil || closeErr != nil {
		if closeErr != nil {
			closeErr = fmt.Errorf("guest shutdown: %w", closeErr)
		}
		return 1, errors.Join(probeErr, closeErr)
	}
	_, _ = fmt.Fprintln(stdout, "[ok] Guest command: Debian Bash and workspace access")
	_, _ = fmt.Fprintln(stdout, "[ok] Guest shutdown")
	return 0, nil
}

func doctorEngine(engine string) (string, error) {
	if runtime.GOARCH != "amd64" || (runtime.GOOS != "linux" && runtime.GOOS != "windows") {
		return "", fmt.Errorf("host: %s/%s is unsupported; use Windows x64 or Linux x86-64", runtime.GOOS, runtime.GOARCH)
	}
	if engine == "auto" {
		if runtime.GOOS == "windows" {
			return "qemu", nil
		}
		return "uml", nil
	}
	if engine == "qemu" || (engine == "uml" && runtime.GOOS == "linux") {
		return engine, nil
	}
	return "", fmt.Errorf("engine: %q is unavailable on %s; use --engine auto", engine, runtime.GOOS)
}

func checkDoctorFile(path string) error {
	info, err := os.Stat(path) //nolint:gosec // The local CLI user supplies the exact file to check.
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return fmt.Errorf("%s must be a non-empty regular file", path)
	}
	file, err := os.Open(path) //nolint:gosec // Check readability of the user-selected file.
	if err != nil {
		return err
	}
	return file.Close()
}

func checkDoctorTemp() error {
	dir, err := os.MkdirTemp("", "assistant-sandbox-doctor-")
	if err != nil {
		return err
	}
	return os.Remove(dir)
}

func checkDoctorWorkspace(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", path)
	}
	folder, err := os.Open(path) //nolint:gosec // Check readability of the user-selected workspace.
	if err != nil {
		return "", err
	}
	defer func() { _ = folder.Close() }()
	if _, err := folder.Readdirnames(1); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return path, nil
}

func doctorGuest(ctx context.Context, guest *sandbox.Sandbox, stderr io.Writer, output *sync.Mutex) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	job, err := guest.Exec(`set -e
. /etc/os-release
test "$ID" = debian || { echo 'Expected a Debian guest' >&2; exit 1; }
test "$(uname -m)" = x86_64 || { echo 'Expected an x86-64 guest' >&2; exit 1; }
test "$PWD" = /root/workspace || { echo 'Expected Bash in /root/workspace' >&2; exit 1; }
ls -a . >/dev/null`, sandbox.ExecOptions{Timeout: 8 * time.Second})
	if err != nil {
		return fmt.Errorf("guest command submission: %w", err)
	}
	code, err := reportExecution(ctx, job, false, output, io.Discard, stderr)
	if err != nil {
		return fmt.Errorf("guest command: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("guest command exited with status %d; inspect the guest diagnostics above", code)
	}
	return nil
}
