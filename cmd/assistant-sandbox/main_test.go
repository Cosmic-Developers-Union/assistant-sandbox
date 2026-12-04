// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux && amd64

package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCLISingleExecutionUsesVMAndHostMount 验证 R02:单次执行经同一
// 原生 VM + 客体 Bash,并把授权工作区挂载为 /root/workspace。
func TestCLISingleExecutionUsesVMAndHostMount(t *testing.T) {
	dir := t.TempDir()
	output, diagnostic := &bytes.Buffer{}, &bytes.Buffer{}
	code, err := run(t.Context(), []string{"--dir", dir, "-c", `
set -e
. /etc/os-release
test "$ID" = debian && test "$VERSION_ID" = 13
test "$(getconf GNU_LIBC_VERSION | cut -d' ' -f1)" = glibc
test "$(cat /sys/block/ubda/ro)" = 1
test "$PWD" = "$HOME/workspace"
test "$HISTFILE" = "$XDG_STATE_HOME/bash/history"
test "$(stat -c %a "$XDG_RUNTIME_DIR")" = 700
printf cli-ok
printf data > file
`}, strings.NewReader(""), output, diagnostic)
	if err != nil || code != 0 || output.String() != "cli-ok" {
		t.Fatalf("code=%d err=%v out=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
	data, err := os.ReadFile(filepath.Join(dir, "file"))
	if err != nil || string(data) != "data" {
		t.Fatalf("宿主文件=%q err=%v", data, err)
	}
}

// TestCLISessionKeepsSameVM 验证 R02:持续会话仍共享同一 VM 与
// shell 进程状态,不另造内核。
func TestCLISessionKeepsSameVM(t *testing.T) {
	dir := t.TempDir()
	output, diagnostic := &bytes.Buffer{}, &bytes.Buffer{}
	input := "X=kept\nprintf \"$X\"; printf session > /root/workspace/session\n"
	code, err := run(t.Context(), []string{"--dir", dir, "--session"}, strings.NewReader(input), output, diagnostic)
	if err != nil || code != 0 || output.String() != "kept" {
		t.Fatalf("code=%d err=%v out=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
	data, err := os.ReadFile(filepath.Join(dir, "session"))
	if err != nil || string(data) != "session" {
		t.Fatalf("会话文件=%q err=%v", data, err)
	}
}

// TestCLIDryRunIsSideEffectFree 验证 debug/verbose/dry-run 行为明确。
func TestCLIDryRunIsSideEffectFree(t *testing.T) {
	dir := t.TempDir()
	output, diagnostic := &bytes.Buffer{}, &bytes.Buffer{}
	code, err := run(t.Context(), []string{"--dir", dir, "--dry-run", "--debug", "-c", "printf never > /root/workspace/file"}, strings.NewReader(""), output, diagnostic)
	if err != nil || code != 0 || output.Len() != 0 ||
		!strings.Contains(diagnostic.String(), "工作区=") ||
		!strings.Contains(diagnostic.String(), "shell=bash") {
		t.Fatalf("code=%d err=%v out=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "file")); !os.IsNotExist(err) {
		t.Fatalf("dry-run 产生副作用: %v", err)
	}
}

func TestCLIVersion(t *testing.T) {
	var output, diagnostic bytes.Buffer
	code, err := run(t.Context(), []string{"--version"}, strings.NewReader(""), &output, &diagnostic)
	if err != nil || code != 0 || !strings.Contains(output.String(), "assistant-sandbox") {
		t.Fatalf("code=%d err=%v out=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
}

func TestCLIEmptyCommandDoesNotReadStandardInput(t *testing.T) {
	stdin, writer := io.Pipe()
	defer func() { _ = stdin.Close(); _ = writer.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() {
		<-ctx.Done()
		_ = writer.CloseWithError(ctx.Err())
	}()
	code, err := run(ctx, []string{"-c", ""}, stdin, io.Discard, io.Discard)
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
}

func TestCLIVerboseVersionAndBackend(t *testing.T) {
	var output, diagnostic bytes.Buffer
	code, err := run(t.Context(), []string{"--verbose", "-c", "printf ok"},
		strings.NewReader(""), &output, &diagnostic)
	want := "assistant-sandbox " + version + " (linux/amd64)\n"
	if err != nil || code != 0 || output.String() != "ok" || diagnostic.String() != want {
		t.Fatalf("code=%d err=%v stdout=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
}

// TestCLIDefaultDoesNotMountWorkingDirectory 验证安全默认:未显式指定
// --dir 时,宿主当前目录不会成为客体 /root/workspace;写入只留在临时 VM 内。
func TestCLIDefaultDoesNotMountWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	original, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(original) })
	output, diagnostic := &bytes.Buffer{}, &bytes.Buffer{}
	code, err := run(t.Context(), []string{"-c", "printf data > /root/workspace/private"}, strings.NewReader(""), output, diagnostic)
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v stdout=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "private")); !os.IsNotExist(err) {
		t.Fatalf("默认行为把当前目录挂载到了 /root/workspace: %v", err)
	}
}

func TestCLINativeShellSelection(t *testing.T) {
	dir := t.TempDir()
	output, diagnostic := &bytes.Buffer{}, &bytes.Buffer{}
	code, err := run(t.Context(), []string{"--dir", dir, "-c", `printf '%s\n' "$BASH_VERSION"; ls /root/workspace`}, strings.NewReader(""), output, diagnostic)
	if err != nil || code != 0 || strings.TrimSpace(output.String()) == "" {
		t.Fatalf("bash: code=%d err=%v stdout=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
	output.Reset()
	diagnostic.Reset()
	code, err = run(t.Context(), []string{"--dir", dir, "--shell", "sh", "-c", `printf '%s' "$0"`}, strings.NewReader(""), output, diagnostic)
	if err != nil || code != 0 || output.String() != "/bin/sh" {
		t.Fatalf("sh: code=%d err=%v stdout=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
	output.Reset()
	diagnostic.Reset()
	code, err = run(t.Context(), []string{"--dir", dir, "--shell", "zsh", "-c", "true"}, strings.NewReader(""), output, diagnostic)
	if err == nil || code == 0 || !strings.Contains(err.Error(), "当前支持 Bash 和 POSIX sh") {
		t.Fatalf("zsh 应明确拒绝: code=%d err=%v", code, err)
	}
}

func TestCLIDevelopmentTools(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	script := `set -eu
python3 -c 'print("python-ok")'
python3 -m venv /tmp/assistant-venv
/tmp/assistant-venv/bin/python -m pip --version >/dev/null
pkg-config --exists python3
node -e 'process.stdout.write("node-ok\n")'
npm --version >/dev/null
test -r /usr/include/node/node_api.h
for tool in curl file jq less ssh tree unzip xz zip zstd; do
    command -v "$tool" >/dev/null
done
git --version >/dev/null
mkdir -p /root/workspace/repo
cd /root/workspace/repo
git init -q
git config user.name dev
git config user.email dev@example.test
printf 'hello\n' > README
git add README
git commit -qm initial
test -n "$(git rev-parse HEAD)"
apt --version >/dev/null
test -r /proc/sys/kernel/osrelease
test -r /proc/self/status
test "$(ps -p "$$" -o comm=)" = bash
top -b -n 1 >/tmp/top.txt
grep -q '^top -' /tmp/top.txt
cd /root/workspace
printf 'int main(void){return 0;}\n' > /root/workspace/dev.c
tcc -o dev-tcc dev.c
./dev-tcc
printf 'all:\n\t$(CC) -o dev-c dev.c\n\t$(CXX) -x c++ -o dev-cxx dev.c\n' > Makefile
make --silent CC=gcc CXX=g++
./dev-c
./dev-cxx
printf 'tools-ok\n'`
	output, diagnostic := &bytes.Buffer{}, &bytes.Buffer{}
	code, err := run(ctx, []string{"--dir", dir, "-c", script}, strings.NewReader(""), output, diagnostic)
	if err != nil || code != 0 ||
		output.String() != "python-ok\nnode-ok\ntools-ok\n" {
		t.Fatalf("dev tools: code=%d err=%v stdout=%q stderr=%q",
			code, err, output.String(), diagnostic.String())
	}
}

func TestCLIExecTruncationFails(t *testing.T) {
	var output, diagnostic bytes.Buffer
	code, err := run(t.Context(), []string{"exec", "head -c 70000 /dev/zero"}, nil, &output, &diagnostic)
	if err != nil || code == 0 || output.Len() != 64<<10 || !strings.Contains(diagnostic.String(), "output truncated") {
		t.Fatalf("code=%d err=%v output bytes=%d diagnostic=%q", code, err, output.Len(), diagnostic.String())
	}
}
