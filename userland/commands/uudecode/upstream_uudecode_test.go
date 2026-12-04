// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package uudecodecmd

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/userland/toolcompat"
)

func runTool(t *testing.T, dir, stdin string, args ...string) (string, string, int) {
	return runToolEnv(t, dir, stdin, nil, args...)
}

func runToolEnv(t *testing.T, dir, stdin string, env []string, args ...string) (string, string, int) {
	t.Helper()
	bindDir(t, dir)
	clearUmask(t)
	var out, err bytes.Buffer
	rc := &toolcompat.RunContext{Ctx: context.Background(), Dir: dir, Env: env, Stdio: toolcompat.Stdio{In: strings.NewReader(stdin), Out: &out, Err: &err}}
	code := cmd.Run(rc, args)
	return out.String(), err.String(), code
}

const catFixture = "noise before header\nbegin 640 cat.txt\n#0V%T\n \nend\n"

func TestDecodeHeaderOutputAndMode(t *testing.T) {
	dir := t.TempDir()
	_, errb, code := runTool(t, dir, catFixture)
	if code != 0 || errb != "" {
		t.Fatalf("err=%q code=%d", errb, code)
	}
	b, err := os.ReadFile(filepath.Join(dir, "cat.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "Cat" {
		t.Fatalf("content %q", b)
	}
	if info, err := os.Stat(filepath.Join(dir, "cat.txt")); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("mode=%v err=%v", info.Mode().Perm(), err)
	}
}

func TestDecodeToStdoutAndFileOperand(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "in.uue"), []byte(catFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errb, code := runTool(t, dir, "ignored", "-o", "/dev/stdout", "in.uue")
	if out != "Cat" || errb != "" || code != 0 {
		t.Fatalf("got (%q,%q,%d)", out, errb, code)
	}
}

func TestHeaderPathnamesAndSymbolicModes(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, errb, code := runTool(t, dir, "begin u=rw,g=r,o= nested/safe\n#0V%T\n \nend\n")
	if code != 0 || errb != "" {
		t.Fatalf("err=%q code=%d", errb, code)
	}
	path := filepath.Join(dir, "nested", "safe")
	if b, err := os.ReadFile(path); err != nil || string(b) != "Cat" {
		t.Fatalf("safe=%q err=%v", b, err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("mode=%v err=%v", info.Mode().Perm(), err)
	}

	abs := filepath.Join(dir, "absolute")
	_, errb, code = runTool(t, dir, "begin 600 "+abs+"\n \nend\n")
	if code != 0 || errb != "" {
		t.Fatalf("absolute err=%q code=%d", errb, code)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Fatal(err)
	}
}

func TestMalformedAndUnsupportedInputs(t *testing.T) {
	for _, in := range []string{"", "begin nope x\n \nend\n", "begin 600 x\n#0V\n \nend\n", "begin 600 x\n#0~%T\n \nend\n", "begin 600 x\n#0V%T\n"} {
		_, errb, code := runTool(t, t.TempDir(), in, "-o", "/dev/stdout")
		if code == 0 || errb == "" {
			t.Errorf("input=%q err=%q code=%d", in, errb, code)
		}
	}
}

func TestClassicBacktickExtensionIsAccepted(t *testing.T) {
	out, errb, code := runTool(t, t.TempDir(), "begin 600 ignored\n#0V%T\n`\nend\n", "-o", "/dev/stdout")
	if code != 0 || errb != "" || out != "Cat" {
		t.Fatalf("got (%q,%q,%d)", out, errb, code)
	}
}

func TestDecodeBase64AndHeaderScanning(t *testing.T) {
	dir := t.TempDir()
	input := "preamble\nbegin 640 first\n#0V%T\n \nend\ntrailer\nbegin-base64 600 second\nRG9uZQ==\n====\n"
	_, errb, code := runTool(t, dir, input)
	if code != 0 || errb != "" {
		t.Fatalf("err=%q code=%d", errb, code)
	}
	for name, want := range map[string]string{"first": "Cat", "second": "Done"} {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
}

func TestPOSIXRejectsMultipleInputFiles(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{
		"one.uue": "begin 600 one\n#0V%T\n \nend\n",
		"two.uue": "begin-base64 600 two\nRG9uZQ==\n====\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, value := range []string{"", "1"} {
		_, errb, code := runToolEnv(t, dir, "", []string{"POSIXLY_CORRECT=" + value}, "one.uue", "two.uue")
		if code != 2 || !strings.Contains(errb, "extra operand") {
			t.Fatalf("POSIXLY_CORRECT=%q multiple inputs: err=%q code=%d", value, errb, code)
		}
	}
	for _, name := range []string{"one", "two"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("usage error created %q: %v", name, err)
		}
	}
}

func TestNonPOSIXDecodesMultipleInputFiles(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{
		"one.uue": "begin 600 one\n#0V%T\n \nend\n",
		"two.uue": "begin-base64 600 two\nRG9uZQ==\n====\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, errb, code := runTool(t, dir, "", "one.uue", "two.uue")
	if code != 0 || errb != "" {
		t.Fatalf("multiple inputs extension: err=%q code=%d", errb, code)
	}
	for name, want := range map[string]string{"one": "Cat", "two": "Done"} {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
}

func TestDecodeOutputLifecycleAndMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out")
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, errb, code := runTool(t, dir, "begin-base64 777 out\nRG9uZ\n====\n")
	if code == 0 || errb == "" {
		t.Fatalf("malformed input: err=%q code=%d", errb, code)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "keep" {
		t.Fatalf("malformed decode changed target: %q, %v", got, err)
	}

	_, errb, code = runTool(t, dir, "begin-base64 777 out\nRG9uZQ==\n====\n")
	if code != 0 || errb != "" {
		t.Fatalf("err=%q code=%d", errb, code)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "Done" {
		t.Fatalf("覆盖后内容 = %q, %v", got, err)
	}

	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o777 {
		t.Fatalf("覆盖后 mode=%v err=%v, want 头里的 0777", info.Mode().Perm(), err)
	}
}

func TestDecodeBase64MalformedDataRules(t *testing.T) {
	dir := t.TempDir()

	_, errb, code := runTool(t, dir, "begin-base64 600 filtered\nQ2?F0\n====\n")
	if code != 0 || errb != "" {
		t.Fatalf("filtered base64: err=%q code=%d", errb, code)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "filtered")); err != nil || string(got) != "Cat" {
		t.Fatalf("filtered = %q, %v", got, err)
	}
	for _, input := range []string{
		"begin-base64 600 bad\nQ2F0====\n====\n",
		"begin-base64 600 bad\nQ2F0\n",
	} {
		path := filepath.Join(dir, "bad")
		if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, errb, code := runTool(t, dir, input)
		if code == 0 || errb == "" {
			t.Errorf("input=%q err=%q code=%d", input, errb, code)
		}
	}
}

func TestHeaderAndOutputOverrideStdoutDistinctions(t *testing.T) {
	dir := t.TempDir()
	out, errb, code := runTool(t, dir, "begin-base64 600 /dev/stdout\nQ2F0\n====\n")
	if code != 0 || errb != "" || out != "Cat" {
		t.Fatalf("/dev/stdout got (%q,%q,%d)", out, errb, code)
	}

	out, errb, code = runTool(t, dir, "begin-base64 600 -\nQ2F0\n====\n")
	if code != 0 || errb != "" || out != "Cat" {
		t.Fatalf("dash header got (%q,%q,%d)", out, errb, code)
	}
	if _, err := os.Stat(filepath.Join(dir, "-")); !os.IsNotExist(err) {
		t.Fatalf("dash header created a pathname: %v", err)
	}
	out, errb, code = runTool(t, dir, "begin-base64 600 ignored\nQ2F0\n====\n", "-o", "-")
	if code != 0 || errb != "" || out != "" {
		t.Fatalf("dash override got (%q,%q,%d)", out, errb, code)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "-")); err != nil || string(got) != "Cat" {
		t.Fatalf("dash override file = %q, %v", got, err)
	}
}

func TestOverwriteExistingRegularPreservesHardlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	alias := filepath.Join(dir, "alias")
	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(target, alias); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	before, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	_, errb, code := runTool(t, dir, "begin-base64 640 target\nRG9uZQ==\n====\n")
	if code != 0 || errb != "" {
		t.Fatalf("err=%q code=%d", errb, code)
	}
	after, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("overwrite replaced the existing file object")
	}
	if got, err := os.ReadFile(alias); err != nil || string(got) != "Done" {
		t.Fatalf("hardlink content=%q err=%v", got, err)
	}
}

func TestInputFileCanAlsoBeDecodedOutput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.uue")
	payload := bytes.Repeat([]byte("same input and output\n"), 512)
	var encoded strings.Builder
	encoded.WriteString("begin-base64 600 archive.uue\n")
	for remaining := payload; len(remaining) > 0; {
		n := min(57, len(remaining))
		encoded.WriteString(base64.StdEncoding.EncodeToString(remaining[:n]))
		encoded.WriteByte('\n')
		remaining = remaining[n:]
	}
	encoded.WriteString("====\n")
	if err := os.WriteFile(path, []byte(encoded.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	_, errb, code := runTool(t, dir, "", "archive.uue")
	if code != 0 || errb != "" {
		t.Fatalf("err=%q code=%d", errb, code)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("decoded output length=%d err=%v; want length=%d", len(got), err, len(payload))
	}
}

func TestDecodedModeUsesOnlyAccessBits(t *testing.T) {
	dir := t.TempDir()
	_, errb, code := runTool(t, dir, "begin 07777 out\n \nend\n")
	if code != 0 || errb != "" {
		t.Fatalf("got (%q,%d)", errb, code)
	}
	info, err := os.Stat(filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o777 || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		t.Fatalf("mode = %v", info.Mode())
	}
	for _, mode := range []string{"u=rwxs", "a=rwt"} {
		_, errb, code = runTool(t, dir, "begin "+mode+" bad\n \nend\n")
		if code == 0 || !strings.Contains(errb, "malformed 'begin' line") {
			t.Errorf("mode %q: err=%q code=%d", mode, errb, code)
		}
	}
}

func TestChmodFailureIsWarningAndNonfatal(t *testing.T) {
	old := chmodDecodedFile
	chmodDecodedFile = func(string, os.FileMode) error { return errors.New("injected chmod failure") }
	t.Cleanup(func() { chmodDecodedFile = old })
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "out"), []byte("existing\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, errb, code := runTool(t, dir, "begin 777 out\n#0V%T\n \nend\n")
	if code != 0 || !strings.Contains(errb, "warning: cannot set permissions: injected chmod failure") {
		t.Fatalf("err=%q code=%d", errb, code)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "out")); err != nil || string(got) != "Cat" {
		t.Fatalf("decoded output = %q, %v", got, err)
	}
	posixDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(posixDir, "out"), []byte("existing\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, errb, code = runToolEnv(t, posixDir, "begin 777 out\n#0V%T\n \nend\n", []string{"POSIXLY_CORRECT=1"})
	if code != 0 || errb != "" {
		t.Fatalf("POSIX chmod failure: err=%q code=%d", errb, code)
	}
	if got, err := os.ReadFile(filepath.Join(posixDir, "out")); err != nil || string(got) != "Cat" {
		t.Fatalf("POSIX decoded output = %q, %v", got, err)
	}
}
