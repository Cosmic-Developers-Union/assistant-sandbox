// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stringscmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	commandtest "github.com/Cosmic-Developers-Union/assistant-sandbox/internal/testutil"
	"mvdan.cc/sh/v3/interp"
)

func TestGuestAdapter(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bin"), []byte("abc\x00hello world\x00"), 0600); err != nil {
		t.Fatal(err)
	}
	result := commandtest.Run(t, Run, dir, []string{"bin"}, "")
	if result.Code != 0 || !strings.Contains(result.Stdout, "hello world") {
		t.Fatalf("端到端得到 %+v", result)
	}
	result = commandtest.Run(t, Run, dir, []string{"absent"}, "")
	if result.Code == 0 || result.Stderr == "" {
		t.Fatalf("缺失输入得到 %+v", result)
	}
	result = commandtest.Run(t, Run, dir, []string{"--bad"}, "")
	if result.Code == 0 {
		t.Fatalf("未知参数得到 %+v", result)
	}
	if got := environ(interp.HandlerContext{}); got != nil {
		t.Fatalf("无环境应返回 nil: %v", got)
	}
	if got := envMap(interp.HandlerContext{}); len(got) != 0 {
		t.Fatalf("无环境应返回空 map: %v", got)
	}
}
