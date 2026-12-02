package sandbox

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"
)

func TestRustSession(t *testing.T) {
	bundle := os.Getenv("ASSISTANT_SANDBOX_BUNDLE")
	if bundle == "" {
		t.Skip("run through make test to use the built bundle")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	session, err := (Runtime{Bundle: bundle}).Open(ctx, Options{}, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	slow, err := session.Exec("printf ready; sleep 30", ExecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	event, err := slow.Next(ctx)
	if err != nil || string(event.Data) != "ready" {
		t.Fatalf("slow command: %+v %v", event, err)
	}
	fast, err := session.Exec("printf fast; printf '\\000\\377' >&2; exit 7", ExecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr []byte
	for {
		event, err = fast.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if event.Type == "finished" {
			break
		}
		if event.Stream == "stdout" {
			stdout = append(stdout, event.Data...)
		} else {
			stderr = append(stderr, event.Data...)
		}
	}
	if string(stdout) != "fast" || !bytes.Equal(stderr, []byte{0, 255}) || event.Outcome.Code != 7 {
		t.Fatalf("finished: stdout=%q stderr=%v event=%+v", stdout, stderr, event)
	}
	if err := session.Cancel(slow.ID); err != nil {
		t.Fatal(err)
	}
	event, err = slow.Next(ctx)
	if err != nil || event.Outcome.Type != "cancelled" {
		t.Fatalf("cancelled: %+v %v", event, err)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
}
