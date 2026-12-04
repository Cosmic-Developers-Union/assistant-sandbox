// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package find

import (
	"os"
	"path/filepath"
	"testing"

	commandtest "github.com/Cosmic-Developers-Union/assistant-sandbox/internal/testutil"
)

func TestVMFilesystemFailuresAreVisible(t *testing.T) {
	for _, tc := range []struct {
		operation string
		args      []string
	}{{"Stat", []string{"."}},
		{"ReadDir", []string{"."}}} {
		t.Run(tc.operation, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "file"), []byte("value"), 0600); err != nil {
				t.Error(err)
			}
			if err := os.Mkdir(filepath.Join(dir, "sub"), 0700); err != nil {
				t.Error(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "sub", "child"), []byte("child"), 0600); err != nil {
				t.Error(err)
			}
			result := commandtest.RunFault(t, Run, dir, tc.args, "", tc.operation)
			if result.Code == 0 || result.Stderr == "" {
				t.Fatal(tc.operation, result)
			}
		})
	}
}

func TestVMCommandParameterAndDirectorySemantics(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		input string
		code  int
	}{{[]string{".", "-type", "f"}, "", 0},
		{[]string{".", "-type", "d"}, "", 0},
		{[]string{".", "-type", "p"}, "", 2},
		{[]string{".", "-other", "x"}, "", 2},
		{[]string{".", "-name", "["}, "", 2},
		{[]string{".", "-name", "no-match"}, "", 0}} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "file"), []byte("value"), 0600); err != nil {
			t.Error(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "other"), []byte("other"), 0600); err != nil {
			t.Error(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "occupied"), []byte("occupied"), 0600); err != nil {
			t.Error(err)
		}
		if err := os.Mkdir(filepath.Join(dir, "sub"), 0700); err != nil {
			t.Error(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "sub", "child"), []byte("child"), 0600); err != nil {
			t.Error(err)
		}
		result := commandtest.Run(t, Run, dir, tc.args, tc.input)
		if result.Code != tc.code {
			t.Fatal(tc.args, result)
		}
	}
}
