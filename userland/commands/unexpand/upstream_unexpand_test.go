// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package unexpandcmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/userland/toolcompat"
)

func runUnexpand(t *testing.T, input string, args ...string) (string, string, int) {
	t.Helper()
	var out, err bytes.Buffer
	rc := &toolcompat.RunContext{Ctx: context.Background(), Dir: guestDir(t), Stdio: toolcompat.Stdio{In: strings.NewReader(input), Out: &out, Err: &err}}
	code := run(rc, args)
	return out.String(), err.String(), code
}

func TestUnexpandLeadingBlanks(t *testing.T) {
	out, stderr, code := runUnexpand(t, "        x\nx        y\n")
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "\tx\nx        y\n"; out != want {
		t.Fatalf("out=%q want %q", out, want)
	}
}

func TestUnexpandAllAndFile(t *testing.T) {
	dir := guestDir(t)
	name := filepath.Join(dir, "in.txt")
	if err := os.WriteFile(name, []byte("x   y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	rc := &toolcompat.RunContext{Ctx: context.Background(), Dir: dir, Stdio: toolcompat.Stdio{Out: &out, Err: &stderr}}
	code := run(rc, []string{"-a", "-t", "4", "in.txt"})
	if code != 0 || stderr.String() != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr.String())
	}
	if want := "x\ty\n"; out.String() != want {
		t.Fatalf("out=%q want %q", out.String(), want)
	}
}

func TestPOSIXOptionsEndAtFirstOperand(t *testing.T) {
	dir := guestDir(t)
	for name, body := range map[string]string{"empty": "", "-t": "abc\n", "--": "def\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		operand string
		want    string
	}{{"-t", "abc\n"}, {"--", "def\n"}} {
		var out, errb bytes.Buffer
		rc := &toolcompat.RunContext{Ctx: context.Background(), Dir: dir, Env: []string{"POSIXLY_CORRECT=1"}, Stdio: toolcompat.Stdio{Out: &out, Err: &errb}}
		code := run(rc, []string{"empty", tc.operand})
		if code != 0 || errb.String() != "" || out.String() != tc.want {
			t.Fatalf("post-operand %q: code=%d stdout=%q stderr=%q", tc.operand, code, out.String(), errb.String())
		}
	}
}

func TestUnexpandTabsImpliesAll(t *testing.T) {
	out, stderr, code := runUnexpand(t, "x   y\n", "-t", "4")
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "x\ty\n"; out != want {
		t.Fatalf("out=%q want %q", out, want)
	}
}

func TestUnexpandNoUTF8CountsBytes(t *testing.T) {
	out, stderr, code := runUnexpand(t, "é  x\n", "-a", "-t", "4")
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "é  x\n"; out != want {
		t.Fatalf("default UTF-8 out=%q want %q", out, want)
	}
	out, stderr, code = runUnexpand(t, "é  x\n", "-U", "-a", "-t", "4")
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "é\tx\n"; out != want {
		t.Fatalf("-U out=%q want %q", out, want)
	}
}

func TestUnexpandPreservesMalformedUTF8(t *testing.T) {
	input := "\xff       x\n"
	out, stderr, code := runUnexpand(t, input, "-a")
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "\xff\tx\n"; out != want {
		t.Fatalf("out=%q want %q", out, want)
	}
}

func TestUnexpandFirstOnlyOverridesAll(t *testing.T) {
	out, stderr, code := runUnexpand(t, "x   y\n", "-a", "-f", "-t", "4")
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "x   y\n"; out != want {
		t.Fatalf("out=%q want %q", out, want)
	}
}

func TestUnexpandSingleInteriorSpaceStays(t *testing.T) {

	out, stderr, code := runUnexpand(t, "aaaaaaa b\n", "-a")
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "aaaaaaa b\n"; out != want {
		t.Fatalf("out=%q want %q", out, want)
	}

	out, _, _ = runUnexpand(t, "aaaaaa  b\n", "-a")
	if want := "aaaaaa\tb\n"; out != want {
		t.Fatalf("out=%q want %q", out, want)
	}
}

func TestUnexpandSingleLeadingBlankConverts(t *testing.T) {

	out, stderr, code := runUnexpand(t, " x\n", "--first-only", "-t", "1")
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "\tx\n"; out != want {
		t.Fatalf("out=%q want %q", out, want)
	}
}

func TestUnexpandBlanksBeyondLastStopUnchanged(t *testing.T) {
	out, stderr, code := runUnexpand(t, "      x\n", "-t", "2,4")
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "\t\t  x\n"; out != want {
		t.Fatalf("out=%q want %q", out, want)
	}
}

func TestUnexpandSpaceBeforeTabAbsorbed(t *testing.T) {

	out, stderr, code := runUnexpand(t, "a \tb\n", "-a")
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "a\tb\n"; out != want {
		t.Fatalf("out=%q want %q", out, want)
	}
}

func TestUnexpandBackspaceDecrementsColumn(t *testing.T) {

	out, stderr, code := runUnexpand(t, "ab\b   c\n", "-a", "-t", "4")
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "ab\b\tc\n"; out != want {
		t.Fatalf("out=%q want %q", out, want)
	}
}

func TestUnexpandRepeatedTabsAccumulate(t *testing.T) {
	out, stderr, code := runUnexpand(t, "      x\n", "-t", "2", "-t", "4")
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if want := "\t\t  x\n"; out != want {
		t.Fatalf("out=%q want %q", out, want)
	}
}

func TestUnexpandRejectsBadTabs(t *testing.T) {
	_, stderr, code := runUnexpand(t, "", "--tabs=4,2")
	if code != 2 || !strings.Contains(stderr, "tab sizes must be ascending") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
}

func TestUnexpandRejectsEmptyTabListFields(t *testing.T) {
	for _, tabs := range []string{"", "4,,8", "4,"} {
		t.Run(tabs, func(t *testing.T) {
			_, stderr, code := runUnexpand(t, "", "--tabs="+tabs)
			if code != 2 || !strings.Contains(stderr, "invalid character") {
				t.Fatalf("tabs=%q code=%d stderr=%q", tabs, code, stderr)
			}
		})
	}
}

func TestUnexpandAcceptsLargeTabStop(t *testing.T) {
	out, stderr, code := runUnexpand(t, "x\n", "-t", "1073741825")
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if out != "x\n" {
		t.Fatalf("out=%q", out)
	}
}
