// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux && amd64

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/filesystem/memfs"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/platform/filesystem"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/clock"
	vmfs "github.com/Cosmic-Developers-Union/assistant-sandbox/vm/fs"
	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"
)

func TestCLIDefaultBackendIdentity(t *testing.T) {
	var output, diagnostic bytes.Buffer
	code, err := run(t.Context(), []string{
		"-c", `printf "%s:%s\n" "$ASSISTANT_SANDBOX_BACKEND" "$(uname -m)"`,
	}, strings.NewReader(""), &output, &diagnostic)
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v stdout=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
	if output.String() != "linux/amd64:x86_64\n" || diagnostic.Len() != 0 {
		t.Fatalf("unexpected default backend stdout=%q stderr=%q", output.String(), diagnostic.String())
	}
}

func TestCLISharedWorkspaceDF(t *testing.T) {
	workspace := t.TempDir()
	var host unix.Statfs_t
	if err := unix.Statfs(workspace, &host); err != nil {
		t.Fatal(err)
	}
	var output, diagnostic bytes.Buffer
	code, err := run(t.Context(), []string{"--dir", workspace, "-c", `
set -e
df -hT | awk '$1 == "workspace" && $2 == "9p" && $NF == "/root/workspace" { found = 1 } END { exit !found }'
stat -f -c '%s %b' /root/workspace
`}, strings.NewReader(""), &output, &diagnostic)
	if err != nil || code != 0 {
		t.Fatalf("code=%d error=%v stdout=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
	blockSize := host.Frsize
	if blockSize <= 0 {
		blockSize = host.Bsize
	}
	if want := fmt.Sprintf("%d %d\n", blockSize, host.Blocks); output.String() != want {
		t.Fatalf("workspace statfs=%q, want %q", output.String(), want)
	}
}

func TestCLINativeBackendIdentity(t *testing.T) {
	output, diagnostic := &bytes.Buffer{}, &bytes.Buffer{}
	code, err := run(t.Context(), []string{
		"--backend=linux/amd64", "--debug",
		"-c", `for tool in python3 node npm git apt; do "$tool" --version >/dev/null || exit 20; done
printf '#include <stdio.h>\nint main(void) { return puts("OK") == EOF; }\n' >/tmp/toolchain.c
tcc -o /tmp/toolchain /tmp/toolchain.c && /tmp/toolchain >/dev/null || exit 21
printf "%s:%s\n" "$ASSISTANT_SANDBOX_BACKEND" "$(uname -m)"`,
	}, strings.NewReader(""), output, diagnostic)
	if err != nil || code != 0 || output.String() != "linux/amd64:x86_64\n" ||
		!strings.Contains(diagnostic.String(), "backend=linux/amd64") {
		t.Fatalf("code=%d err=%v stdout=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
}

func TestCLIUnsupportedNativeProfiles(t *testing.T) {
	for _, flag := range []string{"--allow-guest-rwx=false", "--cpus=2", "--backend=riscv64"} {
		code, err := run(t.Context(), []string{flag, "-c", "true"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
		if code == 0 || err == nil {
			t.Fatalf("flag=%s code=%d error=%v", flag, code, err)
		}
	}
}

func TestCLIUserModeLinuxExecution(t *testing.T) {
	var output, diagnostic bytes.Buffer
	code, err := run(t.Context(), []string{"--backend=linux/amd64", "-c",
		`printf '%s:%s' "$(uname -m)" "$PWD"; printf other >&2; exit 7`,
	}, strings.NewReader(""), &output, &diagnostic)
	if code != 7 || err != nil || output.String() != "x86_64:/root/workspace" || diagnostic.String() != "other" {
		t.Fatalf("code=%d err=%v stdout=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
}

func TestCLIRejectsUnknownBackend(t *testing.T) {
	_, diagnostic := &bytes.Buffer{}, &bytes.Buffer{}
	code, err := run(t.Context(), []string{"--backend=unknown", "-c", "true"}, strings.NewReader(""), &bytes.Buffer{}, diagnostic)
	if err == nil || code == 0 || !strings.Contains(err.Error(), "unsupported backend") {
		t.Fatalf("code=%d err=%v stderr=%q", code, err, diagnostic.String())
	}
}

func TestCLINativeQCOWPersistenceAndMigration(t *testing.T) {
	root := t.TempDir()
	disk := filepath.Join(root, "state.qcow2")
	workspace := filepath.Join(root, "workspace")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	var output, diagnostic bytes.Buffer
	execShell := func(args ...string) (int, error) {
		output.Reset()
		diagnostic.Reset()
		return run(t.Context(), args, strings.NewReader(""), &output, &diagnostic)
	}
	portable, err := filesystem.OpenQCOWDisk(disk)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := memfs.New(&clock.Virtual{}, memfs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := legacy.Mkdir(t.Context(), "/root", 0o700); err != nil {
		t.Fatal(err)
	}
	imported, err := legacy.Open(t.Context(), "/root/imported", vmfs.Create|vmfs.WriteOnly, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprint(imported, "prior"); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(imported.Close(), portable.Save(t.Context(), legacy), portable.Close()); err != nil {
		t.Fatal(err)
	}
	original, err := os.Stat(disk)
	if err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(root, "blocked.qcow2")
	code, err := execShell("--disk", disk, "--disk", "/bin/sh="+blocked, "--memory=512m", "-c", "true")
	if code == 0 || err == nil || !strings.Contains(err.Error(), "kernel did not start") {
		t.Fatalf("expected boot failure, code=%d err=%v stderr=%q", code, err, diagnostic.String())
	}
	current, err := os.Stat(disk)
	if err != nil || !os.SameFile(current, original) {
		t.Fatalf("migration published before a successful boot: info=%v err=%v", current, err)
	}
	if _, err := os.Stat(disk + ".riscv64.bak"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected backup after failed boot: %v", err)
	}
	if staged, err := filepath.Glob(filepath.Join(root, ".assistant-qcow2-*.tmp")); err != nil || len(staged) != 0 {
		t.Fatalf("failed migration left temporary files: %v, error=%v", staged, err)
	}
	backup := disk + ".riscv64.bak"
	if err := os.WriteFile(backup, []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, err = execShell("--disk", disk, "--dir", workspace, "--memory=512m", "-c", "touch /root/workspace/early")
	if code == 0 || err == nil || !strings.Contains(err.Error(), "backup path is already in use") {
		t.Fatalf("expected migration commit failure, code=%d err=%v stderr=%q", code, err, diagnostic.String())
	}
	if _, err := os.Stat(filepath.Join(workspace, "early")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("guest command ran before migration committed: %v", err)
	}
	if contents, err := os.ReadFile(backup); err != nil || string(contents) != "occupied" {
		t.Fatalf("existing backup was changed: contents=%q err=%v", contents, err)
	}
	if err := os.Remove(backup); err != nil {
		t.Fatal(err)
	}
	// A crash between creating the backup and replacing the original leaves
	// these paths linked to the same inode. Retrying must complete the import.
	if err := os.Link(disk, backup); err != nil {
		t.Fatal(err)
	}

	code, err = execShell("--disk", disk, "--dir", workspace, "--memory=512m", "-c", `
set -e
test "$(uname -m)" = x86_64
test "$(cat /root/imported)" = prior
printf host > /root/workspace/before
mv /root/workspace/before /root/workspace/after
chmod 000 /root/workspace/after
chmod 640 /root/workspace/after
dd if=/dev/zero of=/root/workspace/large bs=65536 count=16 status=none
printf native > /root/committed
exit 7`)
	if err != nil || code != 7 {
		t.Fatalf("migration code=%d err=%v stdout=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
	if _, err := os.Stat(disk + ".riscv64.bak"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(workspace, "after"))
	if err != nil || string(data) != "host" {
		t.Fatalf("host share after=%q err=%v", data, err)
	}
	mode, err := os.Stat(filepath.Join(workspace, "after"))
	if err != nil || mode.Mode().Perm() != 0o640 {
		t.Fatalf("host share permissions: info=%v err=%v", mode, err)
	}
	info, err := os.Stat(filepath.Join(workspace, "large"))
	if err != nil || info.Size() != 1<<20 {
		t.Fatalf("one-megabyte workspace write: info=%v err=%v", info, err)
	}

	code, err = execShell("--disk", disk, "--dir", workspace, "--read-only", "--memory=512m", "-c", `
set -e
test "$(uname -m)" = x86_64
test "$(cat /root/committed)" = native
test "$(cat /root/workspace/after)" = host
grep -q ' /root/workspace ro,.* - 9p workspace ' /proc/self/mountinfo
! touch /root/workspace/refused`)
	if err != nil || code != 0 {
		t.Fatalf("reopen code=%d err=%v stdout=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
}

func TestCLIDiskLayersAndInPlaceWrites(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "system.qcow2")
	workspace := filepath.Join(dir, "work.qcow2")
	args := []string{"--backend=linux/amd64", "--disk", system, "--disk", "/root/workspace=" + workspace, "--memory=512m"}
	exec := func(arguments []string, script string) {
		t.Helper()
		var output, diagnostic bytes.Buffer
		code, err := run(t.Context(), append(arguments, "-c", script), strings.NewReader(""), &output, &diagnostic)
		if err != nil || code != 0 {
			t.Fatalf("command exit=%d error=%v output=%q diagnostic=%q", code, err, output.String(), diagnostic.String())
		}
	}
	exec(args, `
set -e
grep -q ' / overlay ' /proc/mounts
grep -q ' /root/workspace ext4 ' /proc/mounts
grep -q ' /tmp tmpfs ' /proc/mounts
apt --version
printf system >/root/persistent
printf workspace >/root/workspace/persistent
printf temporary >/tmp/persistent
sync`)
	systemInfo, err := os.Stat(system)
	if err != nil {
		t.Fatal(err)
	}
	workspaceInfo, err := os.Stat(workspace)
	if err != nil {
		t.Fatal(err)
	}
	exec(args, `
set -e
test "$(cat /root/persistent)" = system
test "$(cat /root/workspace/persistent)" = workspace
test ! -e /tmp/persistent
printf updated >/root/persistent
printf updated >/root/workspace/persistent
sync`)
	for i, filename := range []string{system, workspace} {
		current, err := os.Stat(filename)
		if err != nil || !os.SameFile(current, []os.FileInfo{systemInfo, workspaceInfo}[i]) {
			t.Fatalf("original QCOW2 inode changed for %q, error=%v", filename, err)
		}
	}
	exec([]string{"--backend=linux/amd64", "--disk", system, "--memory=512m"}, `
set -e
grep -q ' /root/workspace tmpfs ' /proc/mounts
test "$(cat /root/persistent)" = updated
test ! -e /root/workspace/persistent`)
}

func TestCLIBtrfsDiskLayers(t *testing.T) {
	// The fixture is a standalone QCOW2 of an empty 128 MiB single-device
	// Btrfs volume created with mkfs.btrfs and qemu-img convert.
	compressed, err := os.ReadFile("testdata/btrfs.qcow2.zst")
	if err != nil {
		t.Fatal(err)
	}
	decoder, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer decoder.Close()
	data, err := decoder.DecodeAll(compressed, nil)
	if err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(t.TempDir(), "data.qcow2")
	if err := os.WriteFile(disk, data, 0o600); err != nil {
		t.Fatal(err)
	}
	exec := func(diskArgument, script string) {
		t.Helper()
		var output, diagnostic bytes.Buffer
		code, err := run(t.Context(), []string{
			"--backend=linux/amd64", "--memory=512m", "--debug", "--disk", diskArgument, "-c", script,
		}, strings.NewReader(""), &output, &diagnostic)
		if err != nil || code != 0 {
			t.Fatalf("command exit=%d error=%v output=%q diagnostic=%q", code, err, output.String(), diagnostic.String())
		}
	}
	exec("/mnt/data="+disk, `
set -e
grep -q ' /mnt/data .* - btrfs ' /proc/self/mountinfo
printf persistent >/mnt/data/probe
printf temporary >/root/probe
printf temporary >/root/workspace/probe`)
	exec("/root/workspace="+disk, `
set -e
grep -q ' /root/workspace .* - btrfs ' /proc/self/mountinfo
test "$(cat /root/workspace/probe)" = persistent
test ! -e /root/probe`)
	exec(disk, `
set -e
grep -q ' / .* - overlay ' /proc/self/mountinfo
apt --version
printf system >/root/probe
test ! -e /root/workspace/probe`)
	exec(disk, `
set -e
test "$(cat /root/probe)" = system
test ! -e /root/workspace/probe`)
}
