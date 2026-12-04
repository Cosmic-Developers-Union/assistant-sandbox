// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux && amd64

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIDebianPersistentDisk(t *testing.T) {
	root := t.TempDir()
	disk := filepath.Join(root, "dev.qcow2")
	workspace := filepath.Join(root, "project")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	args := []string{"--disk", disk, "--dir", workspace, "--memory=512m"}
	var output, diagnostic bytes.Buffer
	code, err := run(t.Context(), append(args, "-c", `
set -e
apt --version
printf durable >/root/check
printf shared >/root/workspace/before
mv /root/workspace/before /root/workspace/after
ln -s /root/check /root/alias
printf diagnostic >&2
exit 7`), strings.NewReader(""), &output, &diagnostic)
	if err != nil || code != 7 || !strings.Contains(output.String(), "(amd64)") || diagnostic.String() != "diagnostic" {
		t.Fatalf("first boot: code=%d error=%v stdout=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
	content, err := os.ReadFile(filepath.Join(workspace, "after"))
	if err != nil || string(content) != "shared" {
		t.Fatalf("host share: contents=%q error=%v", content, err)
	}

	output.Reset()
	diagnostic.Reset()
	code, err = run(t.Context(), append(args, "--read-only", "-c", `
set -e
test "$(cat /root/alias)" = durable
test "$(cat /root/workspace/after)" = shared
grep -q ' /root/workspace ro,.* - 9p workspace ' /proc/self/mountinfo
if touch /root/workspace/refused; then exit 13; fi
printf verified`), strings.NewReader(""), &output, &diagnostic)
	if err != nil || code != 0 || output.String() != "verified" || !strings.Contains(diagnostic.String(), "Read-only file system") {
		t.Fatalf("reopen: code=%d error=%v stdout=%q stderr=%q", code, err, output.String(), diagnostic.String())
	}
}
