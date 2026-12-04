// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux && amd64

package main

import (
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	seccompNumber = 0
	seccompArch   = 4
	seccompArg0   = 16
	x32SyscallBit = 1 << 30

	bpfLoad  = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS
	bpfEqual = unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K
	bpfBits  = unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K
	bpfRet   = unix.BPF_RET | unix.BPF_K

	allow = unix.SECCOMP_RET_ALLOW
	deny  = unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)
)

func installSeccomp(blockUnixSockets bool) error {
	// On amd64, legacy clone flags are in argument 0. Return ENOSYS for
	// clone3 so libraries can fall back to clone without namespace flags.
	const namespaceFlags = unix.CLONE_NEWCGROUP | unix.CLONE_NEWIPC | unix.CLONE_NEWNET |
		unix.CLONE_NEWNS | unix.CLONE_NEWPID | unix.CLONE_NEWUSER | unix.CLONE_NEWUTS |
		unix.CLONE_NEWTIME
	filters := []unix.SockFilter{
		{Code: bpfLoad, K: seccompArch},
		{Code: bpfEqual, K: unix.AUDIT_ARCH_X86_64, Jt: 1},
		{Code: bpfRet, K: deny},
		{Code: bpfLoad, K: seccompNumber},
		{Code: bpfBits, K: x32SyscallBit, Jf: 1},
		{Code: bpfRet, K: deny},
		{Code: bpfEqual, K: unix.SYS_CLONE3, Jf: 1},
		{Code: bpfRet, K: unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS)},
		{Code: bpfEqual, K: unix.SYS_CLONE, Jf: 4},
		{Code: bpfLoad, K: seccompArg0},
		{Code: bpfBits, K: namespaceFlags, Jf: 1},
		{Code: bpfRet, K: deny},
		{Code: bpfRet, K: allow},
	}
	if blockUnixSockets {
		filters = append(filters, unixSocketFilter()...)
	}
	denied := []uint32{
		unix.SYS_MOUNT, unix.SYS_UMOUNT2, unix.SYS_PIVOT_ROOT, unix.SYS_CHROOT,
		unix.SYS_OPEN_TREE, unix.SYS_MOVE_MOUNT, unix.SYS_FSOPEN, unix.SYS_FSCONFIG,
		unix.SYS_FSMOUNT, unix.SYS_FSPICK, unix.SYS_MOUNT_SETATTR,
		unix.SYS_UNSHARE, unix.SYS_SETNS, unix.SYS_PTRACE,
		unix.SYS_PROCESS_VM_READV, unix.SYS_PROCESS_VM_WRITEV,
		unix.SYS_BPF, unix.SYS_PERF_EVENT_OPEN, unix.SYS_KEYCTL,
		unix.SYS_ADD_KEY, unix.SYS_REQUEST_KEY, unix.SYS_USERFAULTFD,
		unix.SYS_IO_URING_SETUP, unix.SYS_IO_URING_ENTER, unix.SYS_IO_URING_REGISTER,
		unix.SYS_REBOOT, unix.SYS_KEXEC_LOAD, unix.SYS_INIT_MODULE,
		unix.SYS_FINIT_MODULE, unix.SYS_DELETE_MODULE, unix.SYS_IOPL,
		unix.SYS_IOPERM, unix.SYS_SWAPON, unix.SYS_SWAPOFF, unix.SYS_ACCT,
		unix.SYS_SETTIMEOFDAY, unix.SYS_CLOCK_SETTIME, unix.SYS_ADJTIMEX,
		unix.SYS_SYSLOG, unix.SYS_OPEN_BY_HANDLE_AT, unix.SYS_NAME_TO_HANDLE_AT,
		unix.SYS_FANOTIFY_INIT, unix.SYS_QUOTACTL, unix.SYS_SECCOMP, unix.SYS_PIDFD_GETFD,
	}
	for _, number := range denied {
		filters = append(filters,
			unix.SockFilter{Code: bpfEqual, Jf: 1, K: number},
			unix.SockFilter{Code: bpfRet, K: deny})
	}
	return loadSeccomp(append(filters, unix.SockFilter{Code: bpfRet, K: allow}))
}

func unixSocketFilter() []unix.SockFilter {
	return []unix.SockFilter{
		{Code: bpfEqual, K: unix.SYS_SOCKET, Jf: 4},
		{Code: bpfLoad, K: seccompArg0},
		{Code: bpfEqual, K: unix.AF_UNIX, Jf: 1},
		{Code: bpfRet, K: deny},
		{Code: bpfLoad, K: seccompNumber},
	}
}

// Landlock ABI 9 preserves connections between guest processes within the
// ruleset. Older hosts conservatively deny creating connectable Unix sockets
// when filesystem mounts can expose external endpoints.
func restrictFilesystemSockets() error {
	abi, _, err := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if err == 0 && abi >= 9 {
		const resolveUnix = 1 << 16
		attr := uint64(resolveUnix)
		fd, _, err := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr), 0) //nolint:gosec // Landlock takes a pointer to the kernel ruleset struct
		if err == 0 {
			defer func() { _ = unix.Close(int(fd)) }()
			if _, _, err := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0); err == 0 {
				return nil
			}
		}
	}
	return installSeccomp(true)
}
