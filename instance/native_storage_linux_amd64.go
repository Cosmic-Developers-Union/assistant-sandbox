// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux && amd64

package instance

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/guest/hostroot"
	"golang.org/x/sys/unix"
)

const nativeNamespaces = unix.CLONE_NEWUSER | unix.CLONE_NEWNS | unix.CLONE_NEWPID |
	unix.CLONE_NEWNET | unix.CLONE_NEWIPC | unix.CLONE_NEWUTS | unix.CLONE_NEWCGROUP

const nativeInitPath = "/proc/self/fd/7"

func nativeProcessAttributes(namespaces uintptr) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		Cloneflags: namespaces,
		UidMappings: []syscall.SysProcIDMap{
			{ContainerID: 0, HostID: os.Getuid(), Size: 1},
		},
		GidMappings: []syscall.SysProcIDMap{
			{ContainerID: 0, HostID: os.Getgid(), Size: 1},
		},
		Pdeathsig: syscall.SIGKILL,
		Setsid:    true,
	}
}

func createNativeInit() (*os.File, error) {
	const flags = unix.MFD_CLOEXEC | unix.MFD_ALLOW_SEALING
	fd, err := unix.MemfdCreate("assistant-init", flags|unix.MFD_EXEC)
	if errors.Is(err, unix.EINVAL) {
		fd, err = unix.MemfdCreate("assistant-init", flags)
	}
	if err != nil {
		return nil, fmt.Errorf("create trusted native init: %w", err)
	}
	file := os.NewFile(uintptr(fd), "assistant-init")
	defer func() { _ = file.Close() }()
	if err := hostroot.WriteInit(file); err != nil {
		return nil, fmt.Errorf("stage trusted native init: %w", err)
	}
	if err := file.Chmod(0o500); err != nil {
		return nil, err
	}
	const seals = unix.F_SEAL_WRITE | unix.F_SEAL_GROW | unix.F_SEAL_SHRINK | unix.F_SEAL_SEAL
	if _, err := unix.FcntlInt(file.Fd(), unix.F_ADD_SEALS, seals); err != nil {
		return nil, fmt.Errorf("seal trusted native init: %w", err)
	}
	readOnly, err := os.Open(nativeFDPath(file))
	if err != nil {
		return nil, fmt.Errorf("reopen sealed native init: %w", err)
	}
	return readOnly, nil
}

func nativeMountpoint(scratch string) (string, error) {
	mountpoint := filepath.Join(scratch, "root")
	if err := os.Mkdir(mountpoint, 0o700); err != nil {
		return "", fmt.Errorf("create native root mountpoint: %w", err)
	}
	return mountpoint, nil
}

func nativeInitCommand(ctx context.Context, helper *os.File, namespaces uintptr, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, nativeInitPath, args...) //nolint:gosec // fd 7 is the sealed executable from the verified image
	cmd.Dir = "/"
	cmd.Env = []string{"GOMAXPROCS=1"}
	cmd.ExtraFiles = []*os.File{nil, nil, nil, nil, helper}
	cmd.SysProcAttr = nativeProcessAttributes(namespaces)
	return cmd
}

func createNativeRoot(ctx context.Context, helper *os.File) (*os.File, error) {
	sockets, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(sockets[0]) }()
	child := os.NewFile(uintptr(sockets[1]), "tmpfs sender")
	defer func() { _ = child.Close() }()
	cmd := nativeInitCommand(ctx, helper, unix.CLONE_NEWUSER|unix.CLONE_NEWNS, "create-root")
	cmd.ExtraFiles[0] = child
	if data, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("create bounded guest tmpfs: %w: %s", err, data)
	}
	var token [1]byte
	control := make([]byte, unix.CmsgSpace(4))
	_, size, _, _, err := unix.Recvmsg(sockets[0], token[:], control, unix.MSG_CMSG_CLOEXEC|unix.MSG_DONTWAIT)
	if err != nil {
		return nil, fmt.Errorf("receive guest tmpfs: %w", err)
	}
	messages, err := unix.ParseSocketControlMessage(control[:size])
	if err != nil || len(messages) != 1 || token[0] != 1 {
		return nil, errors.New("invalid native tmpfs descriptor message")
	}
	fds, err := unix.ParseUnixRights(&messages[0])
	if err != nil || len(fds) != 1 {
		for _, fd := range fds {
			_ = unix.Close(fd)
		}
		return nil, errors.New("missing native tmpfs descriptor")
	}
	return os.NewFile(uintptr(fds[0]), "guest tmpfs"), nil
}

func nativeFDPath(file *os.File) string {
	return "/proc/self/fd/" + strconv.FormatUint(uint64(file.Fd()), 10)
}
