// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux && amd64

package main

import (
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func sendRootMount() error {
	fd, err := newTmpfs("512m", "65536")
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	return unix.Sendmsg(3, []byte{1}, unix.UnixRights(fd), nil, 0)
}

func newTmpfs(size, inodes string) (int, error) {
	fs, err := unix.Fsopen("tmpfs", unix.FSOPEN_CLOEXEC)
	if err != nil {
		return -1, fmt.Errorf("open tmpfs: %w", err)
	}
	defer func() { _ = unix.Close(fs) }()
	for key, value := range map[string]string{"size": size, "nr_inodes": inodes, "mode": "0700"} {
		if err := unix.FsconfigSetString(fs, key, value); err != nil {
			return -1, fmt.Errorf("set tmpfs %s: %w", key, err)
		}
	}
	if err := unix.FsconfigCreate(fs); err != nil {
		return -1, fmt.Errorf("create tmpfs: %w", err)
	}
	return unix.Fsmount(fs, unix.FSMOUNT_CLOEXEC, unix.MOUNT_ATTR_NOSUID|unix.MOUNT_ATTR_NODEV)
}

func probe(mountpoint string) error {
	root, err := newTmpfs("1m", "64")
	if err != nil {
		return err
	}
	if err := isolateRoot(root, mountpoint, nil); err != nil {
		return err
	}
	if err := bringUpLoopback(); err != nil {
		return err
	}
	if err := dropCapabilities(); err != nil {
		return err
	}
	if err := installSeccomp(false); err != nil {
		return err
	}
	return restrictFilesystemSockets()
}

func isolateRoot(rootFD int, mountpoint string, mounts []string) error {
	if err := ensurePrivateMounts(); err != nil {
		return err
	}
	// Retain a detached mount in the parent and give each Exec its own
	// mount tree over the same bounded tmpfs backing store.
	tree, err := unix.OpenTree(rootFD, "", unix.AT_EMPTY_PATH|unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC)
	_ = unix.Close(rootFD)
	if err != nil {
		return fmt.Errorf("clone guest mount: %w", err)
	}
	defer func() { _ = unix.Close(tree) }()
	target, err := unix.Openat2(unix.AT_FDCWD, mountpoint, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return fmt.Errorf("open host mountpoint: %w", err)
	}
	err = attachMount(tree, target)
	_ = unix.Close(target)
	if err != nil {
		return fmt.Errorf("attach guest mount: %w", err)
	}
	if err := configureRoot(tree, mounts); err != nil {
		return err
	}
	if err := unix.Fchdir(tree); err != nil {
		return fmt.Errorf("enter guest root mount: %w", err)
	}
	if err := unix.PivotRoot(".", "."); err != nil {
		return fmt.Errorf("pivot_root: %w", err)
	}
	if err := unix.Unmount(".", unix.MNT_DETACH); err != nil {
		return fmt.Errorf("detach old root: %w", err)
	}
	return unix.Chdir("/")
}

func configureRoot(root int, mounts []string) error {
	dev, err := openMountTarget(root, "dev")
	if err != nil {
		return fmt.Errorf("open guest dev: %w", err)
	}
	defer func() { _ = unix.Close(dev) }()
	if err := applyDevices(dev); err != nil {
		return err
	}
	for _, assignment := range mounts {
		if err := applyMount(root, assignment); err != nil {
			return err
		}
	}
	proc, err := openMountTarget(root, "proc")
	if err != nil {
		return fmt.Errorf("open guest proc: %w", err)
	}
	defer func() { _ = unix.Close(proc) }()
	if err := unix.Mount("proc", fdPath(proc), "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return fmt.Errorf("mount guest proc: %w", err)
	}
	return nil
}

// Pin each directory before operating on entries. All path components are
// on the same guest filesystem and renames cannot move them to a host mount.
func openMountTarget(root int, name string) (int, error) {
	const mode = unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC
	const resolve = unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV
	relative := strings.TrimPrefix(path.Clean("/"+name), "/")
	directory := root
	for component := range strings.SplitSeq(relative, "/") {
		if err := unix.Mkdirat(directory, component, 0o750); err != nil && !errors.Is(err, unix.EEXIST) {
			if directory != root {
				_ = unix.Close(directory)
			}
			return -1, err
		}
		next, err := unix.Openat2(directory, component, &unix.OpenHow{Flags: mode, Resolve: resolve})
		if directory != root {
			_ = unix.Close(directory)
		}
		if err != nil {
			return -1, err
		}
		directory = next
	}
	return directory, nil
}

func applyDevices(target int) error {
	dev, err := newTmpfs("64k", "64")
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(dev) }()
	if err := attachMount(dev, target); err != nil {
		return fmt.Errorf("mount guest devices: %w", err)
	}
	for _, name := range []string{"null", "zero", "full", "random", "urandom"} {
		source := path.Join("/dev", name)
		var info unix.Stat_t
		if err := unix.Stat(source, &info); err != nil {
			return fmt.Errorf("stat host device %s: %w", source, err)
		}
		if info.Mode&unix.S_IFMT != unix.S_IFCHR {
			return fmt.Errorf("host device %s is not a character device", source)
		}
		mountpoint, err := unix.Openat(dev, name, unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC, 0o600)
		if err != nil {
			return fmt.Errorf("create guest device %s: %w", name, err)
		}
		err = unix.Mount(source, fdPath(mountpoint), "", unix.MS_BIND, "")
		_ = unix.Close(mountpoint)
		if err != nil {
			return fmt.Errorf("mount guest device %s: %w", name, err)
		}
	}
	return unix.Symlinkat("/proc/self/fd/0", dev, "tty")
}

func applyMount(root int, assignment string) error {
	guest, identity, ok := strings.Cut(assignment, "=")
	fields := strings.SplitN(identity, ":", 3)
	if !ok || !path.IsAbs(guest) || guest == "/" || len(fields) != 3 || !path.IsAbs(fields[2]) {
		return errors.New("mount must use absolute GUEST=DEV:INODE:HOST paths with a non-root target")
	}
	source := fields[2]
	host, err := unix.Openat2(unix.AT_FDCWD, source, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return fmt.Errorf("open mount source %s: %w", source, err)
	}
	defer func() { _ = unix.Close(host) }()
	var stat unix.Stat_t
	if err := unix.Fstat(host, &stat); err != nil {
		return fmt.Errorf("stat mount source %s: %w", source, err)
	}
	if fields[0] != strconv.FormatUint(stat.Dev, 10) || fields[1] != strconv.FormatUint(stat.Ino, 10) {
		return fmt.Errorf("mount source %s changed after authorization", source)
	}
	tree, err := unix.OpenTree(host, "", unix.AT_EMPTY_PATH|unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC)
	if err != nil {
		return fmt.Errorf("clone host mount %s: %w", source, err)
	}
	defer func() { _ = unix.Close(tree) }()
	attr := unix.MountAttr{Attr_set: unix.MOUNT_ATTR_NOSUID | unix.MOUNT_ATTR_NODEV}
	if err := unix.MountSetattr(tree, "", unix.AT_EMPTY_PATH, &attr); err != nil {
		return fmt.Errorf("restrict host mount %s: %w", source, err)
	}
	target, err := openMountTarget(root, guest)
	if err != nil {
		return fmt.Errorf("open mount target %s: %w", guest, err)
	}
	defer func() { _ = unix.Close(target) }()
	if err := attachMount(tree, target); err != nil {
		return fmt.Errorf("bind mount %s: %w", guest, err)
	}
	return nil
}

func attachMount(source, target int) error {
	return unix.MoveMount(source, "", target, "", unix.MOVE_MOUNT_F_EMPTY_PATH|unix.MOVE_MOUNT_T_EMPTY_PATH)
}

func fdPath(fd int) string { return "/proc/self/fd/" + strconv.Itoa(fd) }
