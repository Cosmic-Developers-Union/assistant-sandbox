// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package sandbox

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func startTestSandbox(t *testing.T) (*Sandbox, context.Context) {
	t.Helper()
	bundle := os.Getenv("ASSISTANT_SANDBOX_BUNDLE")
	if bundle == "" {
		t.Skip("run through make test to use the built bundle")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 65*time.Second)
	t.Cleanup(cancel)
	sandbox, err := (Runtime{Bundle: bundle}).Create(ctx, Options{
		Engine: os.Getenv("ASSISTANT_SANDBOX_TEST_ENGINE"), MemoryMiB: 768,
	}, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sandbox.Destroy() })
	return sandbox, ctx
}

func shellOutput(t *testing.T, ctx context.Context, shell *ShellSession, script string, options ExecOptions) (string, Event) {
	t.Helper()
	run, err := shell.Run(script, options)
	if err != nil {
		t.Fatal(err)
	}
	var stdout strings.Builder
	for {
		event, err := run.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if event.Type == "finished" {
			return stdout.String(), event
		}
		if event.Stream == "stdout" {
			stdout.Write(event.Data)
		}
	}
}

func TestShellRetainsStateAndSurvivesTimeout(t *testing.T) {
	guest, ctx := startTestSandbox(t)
	first, err := guest.OpenShell(ctx)
	if err != nil {
		t.Fatal(err)
	}
	second, err := guest.OpenShell(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, event := shellOutput(t, ctx, first, "cd /tmp; export STATE=retained; answer() { printf '%s %s' \"$PWD\" \"$STATE\"; }", ExecOptions{})
	if event.Outcome.Type != "exited" || event.Outcome.Code != 0 {
		t.Fatalf("setup: %+v", event)
	}
	output, event := shellOutput(t, ctx, first, "printf partial; sleep 30; printf unexpected", ExecOptions{Timeout: 350 * time.Millisecond})
	if output != "partial" || event.Outcome.Type != "timed_out" || event.ShellClosed {
		t.Fatalf("timeout: %q %+v", output, event)
	}
	output, event = shellOutput(t, ctx, first, "answer", ExecOptions{})
	if output != "/tmp retained" || event.Outcome.Code != 0 {
		t.Fatalf("first shell: %q %+v", output, event)
	}
	output, event = shellOutput(t, ctx, second, "printf '%s %s' \"$PWD\" \"${STATE-unset}\"", ExecOptions{})
	if output != "/root/workspace unset" || event.Outcome.Code != 0 {
		t.Fatalf("second shell: %q %+v", output, event)
	}
	shellOutput(t, ctx, first, "(sleep .05; printf stray) &", ExecOptions{})
	output, event = shellOutput(t, ctx, first, "sleep .15; printf clean", ExecOptions{})
	if output != "clean" || event.Outcome.Code != 0 {
		t.Fatalf("background output leaked into another run: %q %+v", output, event)
	}
	_, event = shellOutput(t, ctx, first, "exit 7", ExecOptions{})
	if event.Outcome.Code != 7 || !event.ShellClosed {
		t.Fatalf("exit: %+v", event)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestVNCControlsSameSandboxDesktop(t *testing.T) {
	guest, ctx := startTestSandbox(t)
	display, err := guest.Desktop(ctx)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := display.OpenVNC(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	reader := bufio.NewReader(connection)
	version, err := reader.ReadString('\n')
	if err != nil || version != "RFB 003.008\n" {
		t.Fatalf("RFB version %q: %v", version, err)
	}
	if _, err := io.WriteString(connection, version); err != nil {
		t.Fatal(err)
	}
	count, err := reader.ReadByte()
	if err != nil || count == 0 {
		t.Fatalf("security options: %d, %v", count, err)
	}
	options := make([]byte, count)
	if _, err := io.ReadFull(reader, options); err != nil {
		t.Fatal(err)
	}
	if _, err := connection.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	var status uint32
	if err := binary.Read(reader, binary.BigEndian, &status); err != nil || status != 0 {
		t.Fatalf("security result: %d, %v", status, err)
	}
	if _, err := connection.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	header := make([]byte, 24)
	if _, err := io.ReadFull(reader, header); err != nil {
		t.Fatal(err)
	}
	if binary.BigEndian.Uint16(header) != 1280 || binary.BigEndian.Uint16(header[2:]) != 800 {
		t.Fatalf("incorrect RFB screen size: %x", header[:4])
	}
	if _, err := connection.Write([]byte{5, 0, 0, 111, 0, 123}); err != nil {
		t.Fatal(err)
	}
	shell, err := guest.OpenShell(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 10; attempt++ {
		output, event := shellOutput(t, ctx, shell, "xdotool getmouselocation --shell", ExecOptions{})
		if event.Outcome.Code == 0 && strings.HasPrefix(output, "X=111\nY=123\n") {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatal("RFB pointer was not applied to the guest display")
}
