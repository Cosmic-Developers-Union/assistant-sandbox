// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package shell

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/capability"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/errno"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/executable"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/fd"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/identity"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/proc"
)

func TestDynamicScriptsAndUnavailableShellCapabilities(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "good"), []byte("basename /work/value"), 0600); err != nil {
		t.Error(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bad"), []byte("cat <(printf value)"), 0600); err != nil {
		t.Error(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "too-big"), []byte(strings.Repeat("x", 4<<20+1)), 0600); err != nil {
		t.Error(err)
	}
	for _, tc := range []struct {
		script  string
		success bool
	}{
		{`eval 'basename /work/value'`, true},
		{`eval 'if'`, false}, {`eval 'cat <(printf value)'`, false},
		{`source good`, true}, {`source bad`, false}, {`source missing`, false}, {`source too-big`, false},
		{`pwd -P`, false}, {`read -t 1 value`, false},
		{`cat <(printf value)`, false}, {`time true`, false},
		// 后台语句已可用(P13 移除旧禁用逻辑):`&` 的作业在后台执行。
		{`echo value &`, true},
	} {
		t.Run(tc.script, func(t *testing.T) {
			var out bytes.Buffer
			err := run(t.Context(), tc.script, dir, nil, strings.NewReader(""), &out, &out)
			if (err == nil) != tc.success {
				t.Fatal(tc.script, err, out.String())
			}
		})
	}
	if _, err := newSession(filepath.Join(dir, "good"), nil, nil, new(bytes.Buffer), new(bytes.Buffer)); err == nil {
		t.Fatal("以文件充当工作目录")
	}
}

func TestRunnerCannotBypassProcessBudgetOrMissingCapabilities(t *testing.T) {
	for _, script := range []string{"probe", "unknown", "printf value > file", "[[ -f file ]]", "printf '%s' *", "source file"} {
		for _, limit := range []int{2, 3} {
			reg, _ := executable.New(map[string]executable.Program{"bash": executable.Func(func(context.Context, proc.Proc) (uint8, error) { return 0, nil }), "probe": executable.Func(func(context.Context, proc.Proc) (uint8, error) { return 0, errno.NotImplemented })})
			kernel, _ := vm.New(vm.Services{Set: capability.Set{FD: fd.New(), Identity: identity.SingleUser{}}, Programs: reg}, limit)
			parent, _ := kernel.Begin(0, "bash", nil, "/", nil, fd.Streams{Output: io.Discard, Error: io.Discard})
			runner, err := NewRunner(kernel, parent, "/", nil, strings.NewReader(""), io.Discard, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			tree, _ := parse(script)

			_ = runner.Run(t.Context(), tree)
			if len(kernel.Processes()) != 2 {
				t.Fatal(script, kernel.Processes())
			}
		}
	}
}
