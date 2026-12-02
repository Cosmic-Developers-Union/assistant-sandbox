package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCLISingleExecutionUsesVMAndHostMount 验证 R02:单次执行经同一
// 原生 VM + 客体 Bash,并把授权工作区挂载为 /work。
func TestCLISingleExecutionUsesVMAndHostMount(t *testing.T) {
	dir := t.TempDir()
	output, diagnostic := &bytes.Buffer{}, &bytes.Buffer{}
	code, err := run(t.Context(), []string{"--tools=minimal", "--dir", dir, "-c", "printf cli-ok; printf data > /work/file"}, strings.NewReader(""), output, diagnostic)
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
	input := "X=kept\nprintf \"$X\"; printf session > /work/session\n"
	code, err := run(t.Context(), []string{"--tools=minimal", "--dir", dir, "--session"}, strings.NewReader(input), output, diagnostic)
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
	code, err := run(t.Context(), []string{"--tools=minimal", "--dir", dir, "--dry-run", "--debug", "-c", "printf never > /work/file"}, strings.NewReader(""), output, diagnostic)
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

func TestCLIVerboseVersionAndBackend(t *testing.T) {
	var output, diagnostic bytes.Buffer
	code, err := run(t.Context(), []string{"--tools=minimal", "--verbose", "-c", "printf ok"},
		strings.NewReader(""), &output, &diagnostic)
	want := "assistant-sandbox " + version + " (riscv64)\n"
	if err != nil || code != 0 || output.String() != "ok" || diagnostic.String() != want {
		t.Fatalf("code=%d err=%v stdout=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
}

// TestCLIDefaultDoesNotMountWorkingDirectory 验证安全默认:未显式指定
// --dir 时,宿主当前目录不会成为客体 /work;写入只留在临时 VM 内。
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
	code, err := run(t.Context(), []string{"--tools=minimal", "-c", "printf data > /work/private"}, strings.NewReader(""), output, diagnostic)
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v stdout=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "private")); !os.IsNotExist(err) {
		t.Fatalf("默认行为把当前目录挂载到了 /work: %v", err)
	}
}

func TestCLINativeShellSelection(t *testing.T) {
	dir := t.TempDir()
	output, diagnostic := &bytes.Buffer{}, &bytes.Buffer{}
	code, err := run(t.Context(), []string{"--tools=minimal", "--dir", dir, "-c", `printf '%s\n' "$BASH_VERSION"; ls /work`}, strings.NewReader(""), output, diagnostic)
	if err != nil || code != 0 || !strings.HasPrefix(output.String(), "5.2.") {
		t.Fatalf("bash: code=%d err=%v stdout=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
	output.Reset()
	diagnostic.Reset()
	code, err = run(t.Context(), []string{"--tools=minimal", "--dir", dir, "--shell", "sh", "-c", `printf '%s' "$0"`}, strings.NewReader(""), output, diagnostic)
	if err != nil || code != 0 || output.String() != "/bin/sh" {
		t.Fatalf("sh: code=%d err=%v stdout=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
	output.Reset()
	diagnostic.Reset()
	code, err = run(t.Context(), []string{"--tools=minimal", "--dir", dir, "--shell", "zsh", "-c", "true"}, strings.NewReader(""), output, diagnostic)
	if err == nil || code == 0 || !strings.Contains(err.Error(), "zsh 暂不支持") {
		t.Fatalf("zsh 应明确拒绝: code=%d err=%v", code, err)
	}
}

func TestCLIDevelopmentTools(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	script := `set -eu
python -c 'print("python-ok")'
node -e 'process.stdout.write("node-ok\n")'
git --version >/dev/null
mkdir -p /work/repo
cd /work/repo
git init -q
git config user.name dev
git config user.email dev@example.test
printf 'hello\n' > README
git add README
git commit -qm initial
test -n "$$(git rev-parse HEAD)"
apk --version >/dev/null
test -r /sys/kernel/osrelease
test -r /proc/self/status
test -x /sbin/init
cd /work
printf 'int main(void){return 0;}\n' > /work/dev.c
cc -o /work/dev /work/dev.c
/work/dev
printf 'tools-ok\n'`
	output, diagnostic := &bytes.Buffer{}, &bytes.Buffer{}
	code, err := run(ctx, []string{"--backend=riscv64", "--dir", dir, "-c", script}, strings.NewReader(""), output, diagnostic)
	if err != nil || code != 0 ||
		output.String() != "python-ok\nnode-ok\ntools-ok\n" {
		t.Fatalf("dev tools: code=%d err=%v stdout=%q stderr=%q",
			code, err, output.String(), diagnostic.String())
	}
}
