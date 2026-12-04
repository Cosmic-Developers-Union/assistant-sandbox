// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux && amd64

// Command assistant-init sets up the Linux guest before running its program.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

func main() {
	runtime.GOMAXPROCS(1)
	runtime.LockOSThread()

	args := os.Args[1:]
	var err error
	switch {
	case len(args) == 1 && args[0] == "create-root":
		err = sendRootMount()
	case len(args) == 2 && args[0] == "probe":
		err = probe(args[1])
	case len(args) == 1 && args[0] == "netproxy":
		os.Exit(runNetProxy())
	default:
		code, err := run(args)
		if err != nil {
			fmt.Fprintf(os.Stderr, "assistant-init: %v\n", err)
		}
		os.Exit(code)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "assistant-init: %v\n", err)
		os.Exit(125)
	}
}

type assignments []string

func (a *assignments) String() string { return strings.Join(*a, " ") }
func (a *assignments) Set(value string) error {
	*a = append(*a, value)
	return nil
}

func run(args []string) (int, error) {
	_ = unix.Close(7) // inherited sealed executable
	flags := flag.NewFlagSet("assistant-init", flag.ContinueOnError)
	mountpoint := flags.String("rootfs", "", "host mountpoint")
	directory := flags.String("chdir", "/", "guest working directory")
	pty := flags.Bool("pty", false, "acquire a controlling terminal")
	egress := flags.Bool("egress", false, "enable egress proxy")
	var mounts, environment assignments
	flags.Var(&mounts, "mount", "target=host mount")
	flags.Var(&environment, "env", "name=value guest environment")
	if err := flags.Parse(args); err != nil {
		return 125, err
	}
	program := flags.Args()
	if !filepath.IsAbs(*mountpoint) || len(program) == 0 {
		return 125, errors.New("missing root mountpoint or guest program")
	}

	const controlFD, gateFD, rootFD, egressFD = 3, 4, 5, 6
	control := os.NewFile(controlFD, "assistant-control")
	if control == nil {
		return 125, errors.New("invalid control descriptor")
	}
	defer func() { _ = control.Close() }()
	unix.CloseOnExec(controlFD)
	fail := func(err error) (int, error) {
		_, _ = fmt.Fprintf(control, "ERROR %v\n", err)
		return 125, err
	}
	gate := os.NewFile(gateFD, "assistant-start-gate")
	if gate == nil {
		return fail(errors.New("invalid start gate descriptor"))
	}
	var token [1]byte
	_, gateErr := io.ReadFull(gate, token[:])
	_ = gate.Close()
	if gateErr != nil {
		return fail(fmt.Errorf("wait for cgroup admission: %w", gateErr))
	}
	unix.CloseOnExec(egressFD)

	if err := isolateRoot(rootFD, *mountpoint, mounts); err != nil {
		return fail(err)
	}
	if err := os.Chdir(*directory); err != nil {
		return fail(fmt.Errorf("enter guest working directory: %w", err))
	}
	if *pty {
		if err := unix.IoctlSetInt(int(os.Stdin.Fd()), unix.TIOCSCTTY, 0); err != nil {
			return fail(fmt.Errorf("acquire controlling terminal: %w", err))
		}
	}
	if err := unix.Sethostname([]byte("sandbox")); err != nil {
		return fail(fmt.Errorf("set guest hostname: %w", err))
	}
	if err := bringUpLoopback(); err != nil {
		return fail(err)
	}
	if err := dropCapabilities(); err != nil {
		return fail(err)
	}
	if err := installSeccomp(false); err != nil {
		return fail(err)
	}
	if *egress {
		if err := startEgressProxy(egressFD); err != nil {
			return fail(err)
		}
		_ = unix.Close(egressFD)
	}
	if len(mounts) > 0 {
		if err := restrictFilesystemSockets(); err != nil {
			return fail(err)
		}
	}
	if _, err := fmt.Fprintf(control, "READY %d\n", os.Getpid()); err != nil {
		return fail(fmt.Errorf("signal readiness: %w", err))
	}
	if err := unix.Exec(program[0], program, environment); err != nil {
		err = fmt.Errorf("exec guest program %s: %w", program[0], err)
		_, _ = fmt.Fprintf(control, "ERROR %v\n", err)
		return 127, err
	}
	return 0, nil
}

func ensurePrivateMounts() error {
	// A recursive slave mount may receive host events but never propagates
	// changes back to the host. Some environments already lock this state.
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return fmt.Errorf("read mount propagation: %w", err)
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		before, _, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		fields := strings.Fields(before)
		if len(fields) < 6 {
			continue
		}
		for _, option := range fields[6:] {
			if strings.HasPrefix(option, "shared:") {
				if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
					return fmt.Errorf("make shared mounts private: %w", err)
				}
				return nil
			}
		}
	}
	return nil
}

func bringUpLoopback() error {
	socket, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open network control socket: %w", err)
	}
	defer func() { _ = unix.Close(socket) }()
	request, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	if err := unix.IoctlIfreq(socket, unix.SIOCGIFFLAGS, request); err != nil {
		return fmt.Errorf("read loopback flags: %w", err)
	}
	request.SetUint16(request.Uint16() | unix.IFF_UP)
	if err := unix.IoctlIfreq(socket, unix.SIOCSIFFLAGS, request); err != nil {
		return fmt.Errorf("bring up loopback: %w", err)
	}
	return nil
}

func dropCapabilities() error {
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("set no_new_privs: %w", err)
	}
	for capability := range 64 {
		err := unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(capability), 0, 0, 0)
		if err != nil && !errors.Is(err, unix.EINVAL) {
			return fmt.Errorf("drop capability %d from bounding set: %w", capability, err)
		}
	}
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3, Pid: 0}
	data := [2]unix.CapUserData{}
	if err := unix.Capset(&header, &data[0]); err != nil {
		return fmt.Errorf("clear effective capabilities: %w", err)
	}
	return nil
}

func loadSeccomp(filters []unix.SockFilter) error {
	program := unix.SockFprog{Len: uint16(len(filters)), Filter: &filters[0]}                                                  //nolint:gosec // filters are bounded, fixed BPF programs
	if err := unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, uintptr(unsafe.Pointer(&program)), 0, 0); err != nil { //nolint:gosec // prctl takes a pointer to SockFprog
		return fmt.Errorf("install seccomp filter: %w", err)
	}
	runtime.KeepAlive(filters)
	return nil
}
