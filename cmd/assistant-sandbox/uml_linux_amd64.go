package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/guest/hostroot"
	nativeshell "github.com/Cosmic-Developers-Union/assistant-sandbox/guest/native"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/platform/filesystem"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

func runAMD64CLI(ctx context.Context, cfg nativeCLIConfig, disk *filesystem.QCOWDisk, memory uint64, verbose, debug bool) (int, error) {
	disks, err := openUMLDisks(ctx, disk, cfg.volumes, memory)
	if err != nil {
		return 1, err
	}
	defer disks.close()

	work, err := os.MkdirTemp("", "assistant-uml-")
	if err != nil {
		return 1, err
	}
	defer func() { _ = os.RemoveAll(work) }()
	if err := writeUMLBootFiles(ctx, work, cfg, disks); err != nil {
		return 1, err
	}

	var readers, writers [3]*os.File
	bootChannel := "null,fd:5"
	for index := range readers {
		var reader, writer *os.File
		var err error
		if index == 2 && disks.migration != nil {
			reader, writer, err = umlSocketpair("assistant-boot")
			bootChannel = "fd:5"
		} else {
			reader, writer, err = os.Pipe()
		}
		if err != nil {
			return 1, err
		}
		defer func() { _ = reader.Close() }()
		defer func() { _ = writer.Close() }()
		readers[index], writers[index] = reader, writer
	}
	inputChannel := "null"
	var input, keyboard *os.File
	if cfg.interactive {
		input, keyboard, err = os.Pipe()
		if err != nil {
			return 1, err
		}
		defer func() { _ = input.Close() }()
		defer func() { _ = keyboard.Close() }()
		inputChannel = "fd:0"
	}

	kernel := exec.CommandContext(ctx, filepath.Join(work, "linux"), //nolint:gosec // Fixed embedded kernel and validated memory size.
		"initrd=guest.cpio", "rdinit=/init", fmt.Sprintf("mem=%dM", memory>>20),
		"quiet", "console=tty0", "con=null", "con1="+inputChannel+",fd:3",
		"con2=null,fd:4", "con3="+bootChannel)
	kernel.Dir = work
	kernel.Env = []string{"HOME=" + work, "TMPDIR=" + work, "LANG=C", "LD_LIBRARY_PATH=."}
	var bootLog umlBootLog
	if debug {
		kernel.Stdout, kernel.Stderr = &bootLog, &bootLog
		kernel.Args = append(kernel.Args, "con0=fd:2")
	}
	if input != nil {
		kernel.Stdin = input
	}
	kernel.ExtraFiles = writers[:]
	blockDone := make(chan error, len(disks.devices))
	var blockPeers, blockHosts []*os.File
	var startedBlocks int
	defer func() {
		for _, peer := range blockPeers {
			_ = peer.Close()
		}
		for _, host := range blockHosts {
			_ = host.Close()
		}
		for range startedBlocks {
			<-blockDone
		}
	}()
	for i, device := range disks.devices {
		host, guest, err := umlSocketpair("assistant-block")
		if err != nil {
			return 1, err
		}
		blockHosts = append(blockHosts, host)
		blockPeers = append(blockPeers, guest)
		mode := ""
		if device.readOnly {
			mode = "r"
		}
		fd := 3 + len(kernel.ExtraFiles)
		kernel.Args = append(kernel.Args, fmt.Sprintf("ubd%d%s=blockfd-%d-%d", i, mode, fd, device.image.Size()))
		kernel.ExtraFiles = append(kernel.ExtraFiles, guest)
		startedBlocks++
		go func() {
			err := serveUMLBlock(host, device)
			_ = host.Close()
			blockDone <- err
		}()
	}
	archive, closeArchive, err := startUMLArchive(ctx)
	if err != nil {
		return 1, err
	}
	defer closeArchive()
	kernel.Args = append(kernel.Args, fmt.Sprintf("assistant_archive=%d", 3+len(kernel.ExtraFiles)))
	kernel.ExtraFiles = append(kernel.ExtraFiles, archive)
	var guestShare *os.File
	var shareDone chan error
	if cfg.mountWorkspace {
		root, err := os.OpenRoot(cfg.workspace)
		if err != nil {
			return 1, err
		}
		defer func() { _ = root.Close() }()
		host, guest, err := umlSocketpair("assistant-workspace")
		if err != nil {
			return 1, err
		}
		defer func() { _ = host.Close() }()
		defer func() { _ = guest.Close() }()
		shareDone = make(chan error, 1)
		go func() { shareDone <- filesystem.Share9P(root, host, cfg.readOnly) }()
		guestShare = guest
		kernel.Args = append(kernel.Args, fmt.Sprintf("assistant_share=%d", 3+len(kernel.ExtraFiles)))
		kernel.ExtraFiles = append(kernel.ExtraFiles, guestShare)
	}
	var hostInput, guestInput *os.File
	if cfg.session && !cfg.interactive {
		host, guest, err := umlSocketpair("assistant-input")
		if err != nil {
			return 1, err
		}
		hostInput, guestInput = host, guest
		defer func() { _ = hostInput.Close() }()
		defer func() { _ = guestInput.Close() }()
		kernel.Args = append(kernel.Args, fmt.Sprintf("assistant_input=%d", 3+len(kernel.ExtraFiles)))
		kernel.ExtraFiles = append(kernel.ExtraFiles, guestInput)
	}

	kernel.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	killKernel := func() error { return syscall.Kill(-kernel.Process.Pid, syscall.SIGKILL) }
	kernel.Cancel = killKernel
	if err := kernel.Start(); err != nil {
		return 1, err
	}
	if guestInput != nil {
		_ = guestInput.Close()
		go func() {
			_, _ = io.Copy(hostInput, cfg.stdin)
			if control, err := hostInput.SyscallConn(); err == nil {
				_ = control.Control(func(fd uintptr) {
					_ = unix.Shutdown(int(fd), unix.SHUT_WR)
				})
			}
		}()
	}

	for _, peer := range blockPeers {
		_ = peer.Close()
	}
	if guestShare != nil {
		_ = guestShare.Close()
	}
	_ = archive.Close()
	for _, writer := range writers {
		_ = writer.Close()
	}
	if input != nil {
		_ = input.Close()
	}
	boot := bufio.NewReaderSize(readers[2], 64)
	ready := make(chan bool, 1)
	go func() {
		line, err := boot.ReadSlice('\n')
		ready <- err == nil && strings.TrimSpace(string(line)) == "READY"
	}()
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	accepted := false
	select {
	case accepted = <-ready:
	case <-timer.C:
	case <-ctx.Done():
	}
	if !accepted {
		_ = killKernel()
		_ = kernel.Wait()
		if err := ctx.Err(); err != nil {
			return 1, err
		}
		if len(bootLog.data) > 0 {
			return 1, fmt.Errorf("x86-64 user-mode kernel did not start: %s", strings.TrimSpace(string(bootLog.data)))
		}
		return 1, errors.New("x86-64 user-mode kernel did not start")
	}
	if disks.migration != nil {
		// The guest has synced the import and is waiting to start the shell.
		err := disks.migration.Commit(ctx)
		if err == nil {
			_, err = readers[2].WriteString("COMMITTED\n")
		}
		if err != nil {
			_ = killKernel()
			_ = kernel.Wait()
			return 1, fmt.Errorf("activate migrated QCOW2: %w", err)
		}
	}
	if debug {
		_, _ = fmt.Fprintln(cfg.stderr, "debug: backend=linux/amd64 engine=uml")
	}
	if cfg.interactive || verbose {
		_, _ = fmt.Fprintf(cfg.stderr, "assistant-sandbox %s (linux/amd64)\n", version)
	}
	if cfg.interactive {
		terminal := cfg.stdin.(*os.File)
		state, err := term.MakeRaw(int(terminal.Fd()))
		if err != nil {
			_ = killKernel()
			_ = kernel.Wait()
			return 1, err
		}
		defer func() { _ = term.Restore(int(terminal.Fd()), state) }()
		go func() { _, _ = io.Copy(keyboard, terminal) }()
	}
	drained := make(chan struct{}, 2)
	for index, destination := range []io.Writer{cfg.stdout, cfg.stderr} {
		go func() {
			_, _ = io.Copy(destination, readers[index])
			drained <- struct{}{}
		}()
	}
	waitErr := kernel.Wait()

	var blockErr error
	for startedBlocks > 0 {
		blockErr = errors.Join(blockErr, <-blockDone)
		startedBlocks--
	}
	if blockErr != nil && ctx.Err() == nil {
		return 1, blockErr
	}

	drainTimer := time.NewTimer(time.Second)
	defer drainTimer.Stop()
	for range 2 {
		select {
		case <-drained:
		case <-drainTimer.C:
			return 1, errors.New("x86-64 user-mode kernel did not close its console")
		}
	}
	if debug && waitErr != nil {
		if len(bootLog.data) != 0 {
			_, _ = cfg.stderr.Write(bootLog.data)
		}
		select {
		case err := <-shareDone:
			if err != nil && !errors.Is(err, io.EOF) {
				_, _ = fmt.Fprintf(cfg.stderr, "debug: workspace transport: %v\n", err)
			}
		default:
		}
	}
	if ctx.Err() != nil {
		return 1, nil
	}
	if exit, ok := errors.AsType[*exec.ExitError](waitErr); ok && exit.ExitCode() >= 0 {
		return exit.ExitCode(), nil
	}
	if waitErr != nil {
		return 1, waitErr
	}
	return 0, nil
}

func writeUMLBootFiles(ctx context.Context, work string, cfg nativeCLIConfig, disks *umlDisks) error {
	kernel, err := os.OpenFile(filepath.Join(work, "linux"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700) //nolint:gosec // Owner-only executable in a private directory.
	if err != nil {
		return err
	}
	if err := errors.Join(hostroot.WriteUMLKernel(kernel), kernel.Close()); err != nil {
		return err
	}
	loader, err := os.OpenFile(filepath.Join(work, "assistant-ld.so"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700) //nolint:gosec // Fixed name in a private directory.
	if err != nil {
		return err
	}
	libc, err := os.OpenFile(filepath.Join(work, "libc.so.6"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // Fixed name in a private directory.
	if err != nil {
		return errors.Join(err, loader.Close())
	}
	if err := errors.Join(hostroot.WriteUMLRuntime(loader, libc), loader.Close(), libc.Close()); err != nil {
		return err
	}

	image, err := os.OpenFile(filepath.Join(work, "guest.cpio"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // Fixed name in a private directory.
	if err != nil {
		return err
	}
	writer := bufio.NewWriterSize(image, 128<<10)
	return errors.Join(hostroot.WriteUMLInitramfs(ctx, writer, umlInit(cfg, disks), disks.systemFilesystem, disks.imported, cfg.work), writer.Flush(), image.Close())
}

func umlInit(cfg nativeCLIConfig, disks *umlDisks) string {
	var init strings.Builder
	devices := disks.devices
	workspace := umlQuote(guestWorkspace)
	init.WriteString(`#!/bin/busybox sh
set -e
export PATH=/bin:/usr/bin:/sbin:/usr/sbin
bb() { /run/assistant-sandbox/busybox "$@"; }
bb mount -t proc proc /proc
bb mount -t sysfs sysfs /sys
printf '2048\n' >/sys/block/ubda/queue/read_ahead_kb
bb mkdir -p /dev/pts /dev/shm
bb mount -t devpts devpts /dev/pts
bb mount -t tmpfs tmpfs /dev/shm
printf '125\n' >/proc/exitcode
bb hostname sandbox
bb stty -F /dev/tty3 -opost -echo
`)
	for _, key := range slices.Sorted(maps.Keys(cfg.environment)) {
		_, _ = fmt.Fprintf(&init, "export %s=%s\n", key, umlQuote(cfg.environment[key]))
	}
	fmt.Fprintf(&init, "bb mkdir -p %s /run/user\nbb mkdir -m 0700 /run/user/0\n", workspace)
	if cfg.mountWorkspace {
		mountOptions := "trans=fd,rfdno=7,wfdno=7,version=9p2000.L,access=any,cache=none,msize=16384,nodev,nosuid"
		if cfg.readOnly {
			mountOptions += ",ro"
		}
		init.WriteString("exec 7<>/dev/assistant-share\n")
		fmt.Fprintf(&init, "bb mount -t 9p -o %s workspace %s\nexec 7>&-\n", mountOptions, workspace)
	}
	if !cfg.mountWorkspace && !slices.ContainsFunc(devices, func(device umlDiskDevice) bool { return device.target == guestWorkspace }) {
		fmt.Fprintf(&init, "bb mount -t tmpfs -o mode=0755,nosuid,nodev workspace %s\n", workspace)
	}
	if !slices.ContainsFunc(devices, func(device umlDiskDevice) bool { return device.target == "/tmp" }) {
		init.WriteString("bb mount -t tmpfs -o mode=1777,nosuid,nodev tmpfs /tmp\n")
	}
	for index, device := range devices {
		if device.target != "" {
			target := umlQuote(device.target)
			fmt.Fprintf(&init, "bb mkdir -p %s\nbb mount -t %s -o nosuid,nodev /dev/ubd%c %s\n", target, device.filesystem, 'a'+index, target)
		}
	}

	init.WriteString(`bb mkdir -p "$XDG_CONFIG_HOME" "$XDG_DATA_HOME" "$XDG_STATE_HOME/bash" "$XDG_CACHE_HOME"
bb ip link set lo up
/run/assistant-sandbox/apt-relay &
while [ ! -f /run/assistant-sandbox/apt-ready ]; do
    kill -0 "$!" || exit 125
    bb sleep 0.02
done
export http_proxy=http://127.0.0.1:18443
`)
	if !cfg.interactive {
		init.WriteString("export DEBIAN_FRONTEND=noninteractive\n")
		init.WriteString("bb stty -F /dev/tty1 -opost\nbb stty -F /dev/tty2 -opost\n")
	}
	fmt.Fprintf(&init, "cd %s\nprintf 'READY\\n' >/dev/tty3\n", workspace)
	if disks.migration != nil {
		init.WriteString(`IFS= read -r activation </dev/tty3
[ "$activation" = COMMITTED ]
`)
	}
	init.WriteString("set +e\n")
	if cfg.work {
		init.WriteString("dbus-run-session -- /run/assistant-sandbox/work </dev/assistant-input >/dev/tty1 2>/dev/tty2")
	} else {
		writeShellCommand(&init, cfg)
	}
	init.WriteString(`
code=$?
bb sync
printf '%s\n' "$code" >/proc/exitcode
bb poweroff -f
`)
	return init.String()
}

func writeShellCommand(init *strings.Builder, cfg nativeCLIConfig) {
	if cfg.interactive {
		init.WriteString("bb setsid -c ")
	}
	init.WriteString(cfg.shell.Program())
	if cfg.shell == nativeshell.Bash {
		init.WriteString(" --noprofile --norc")
	}
	if cfg.interactive {
		init.WriteString(" -i <>/dev/tty1 >&0 2>&0")
	} else if cfg.session {
		init.WriteString(" -s </dev/assistant-input >/dev/tty1 2>/dev/tty2")
	} else {
		init.WriteString(" -c " + umlQuote(cfg.command) + " </dev/null >/dev/tty1 2>/dev/tty2")
	}
}

func umlQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

type umlBootLog struct{ data []byte }

func (log *umlBootLog) Write(data []byte) (int, error) {
	log.data = append(log.data, data[:min(len(data), (64<<10)-len(log.data))]...)
	return len(data), nil
}
