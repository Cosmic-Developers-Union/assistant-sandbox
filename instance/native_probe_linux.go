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
	"runtime"
	"slices"
	"strings"
	"time"
)

func probeNativeBackend(ctx context.Context) (BackendCapabilities, error) {
	capabilities := BackendCapabilities{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return capabilities, err
	}
	locations, err := visibleNativeCgroups()
	if err != nil {
		return capabilities, err
	}
	capabilities.CgroupV2 = true

	scratch, err := os.MkdirTemp("", "assistant-namespace-probe-")
	if err != nil {
		return capabilities, fmt.Errorf("create namespace probe directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	mountpoint, err := nativeMountpoint(scratch)
	if err != nil {
		return capabilities, err
	}
	helper, err := createNativeInit()
	if err != nil {
		return capabilities, err
	}
	defer func() { _ = helper.Close() }()
	cmd := nativeInitCommand(ctx, helper, nativeNamespaces, "probe", mountpoint)
	if data, err := cmd.CombinedOutput(); err != nil {
		if output := strings.TrimSpace(string(data)); output != "" {
			return capabilities, fmt.Errorf("probe native namespaces, mounts and seccomp: %w (%s)", err, output)
		}
		return capabilities, fmt.Errorf("start rootless namespace probe: %w", err)
	}
	capabilities.Namespaces = true
	capabilities.Seccomp = true

	if _, err := findDelegatedCgroup(ctx, locations); err != nil {
		return capabilities, err
	}
	capabilities.CgroupDelegated = true
	return capabilities, nil
}

func delegatedCgroupDirectory(ctx context.Context) (string, error) {
	locations, err := visibleNativeCgroups()
	if err != nil {
		return "", err
	}
	return findDelegatedCgroup(ctx, locations)
}

type nativeCgroupLocation struct {
	current    string
	mountpoint string
}

func visibleNativeCgroups() ([]nativeCgroupLocation, error) {
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return nil, fmt.Errorf("read current cgroup: %w", err)
	}
	mountinfo, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, fmt.Errorf("read cgroup mounts: %w", err)
	}
	return nativeCgroupLocations(string(data), string(mountinfo))
}

var mountinfoPath = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

func nativeCgroupLocations(cgroup, mountinfo string) ([]nativeCgroupLocation, error) {
	var current string
	for line := range strings.SplitSeq(cgroup, "\n") {
		kind, path, ok := strings.Cut(line, "::")
		if ok && kind == "0" && filepath.IsAbs(path) && filepath.Clean(path) == path {
			current = path
			break
		}
	}
	if current == "" {
		return nil, errors.New("current cgroup v2 path is unavailable")
	}

	var locations []nativeCgroupLocation
	var readOnlyMount string
	for line := range strings.SplitSeq(mountinfo, "\n") {
		mount, filesystem, ok := strings.Cut(line, " - ")
		if !ok || !strings.HasPrefix(filesystem, "cgroup2 ") {
			continue
		}
		fields := strings.Fields(mount)
		if len(fields) < 6 {
			continue
		}
		root := mountinfoPath.Replace(fields[3])
		mountpoint := mountinfoPath.Replace(fields[4])
		if !filepath.IsAbs(root) || filepath.Clean(root) != root || !filepath.IsAbs(mountpoint) || filepath.Clean(mountpoint) != mountpoint {
			continue
		}
		relative, err := filepath.Rel(root, current)
		if err != nil || relative == ".." || strings.HasPrefix(relative, "../") {
			continue
		}
		if !slices.Contains(strings.Split(fields[5], ","), "rw") {
			readOnlyMount = mountpoint
			continue
		}
		locations = append(locations, nativeCgroupLocation{filepath.Join(mountpoint, relative), mountpoint})
	}
	if len(locations) != 0 {
		return locations, nil
	}
	if readOnlyMount != "" {
		return nil, fmt.Errorf("cgroup v2 mount %s is read-only", readOnlyMount)
	}
	return nil, errors.New("no visible cgroup v2 mount covers the current cgroup")
}

func findDelegatedCgroup(ctx context.Context, locations []nativeCgroupLocation) (string, error) {
	var lastErr error
	for _, location := range locations {
		for current := location.current; ; current = filepath.Dir(current) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			if err := probeCgroup(ctx, current); err == nil {
				return current, nil
			} else {
				lastErr = err
			}
			if current == location.mountpoint {
				break
			}
		}
	}
	return "", fmt.Errorf("no writable delegated cgroup: %w", lastErr)
}

func probeCgroup(ctx context.Context, base string) (err error) {
	parent, leaf, err := createNativeCgroup(base, Options{MemoryBytes: 64 << 20, CPUs: 1, MaxProcesses: 8})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.Remove(leaf), os.Remove(parent)) }()
	// The child remains alive until the probe closes its input, keeping
	// migration independent of scheduler timing and leaving the caller put.
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	defer func() { _ = writer.Close() }()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "read -r token || exit 0")
	cmd.Stdin = reader
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start native cgroup probe child: %w", err)
	}
	admitErr := admitNativeProcess(leaf, cmd.Process.Pid, nil)
	_ = writer.Close()
	return errors.Join(admitErr, cmd.Wait())
}
