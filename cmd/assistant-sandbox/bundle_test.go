// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBundleReleaseURL(t *testing.T) {
	t.Setenv("ASSISTANT_SANDBOX_RELEASE_REPOSITORY", "")
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, ".assistant-sandbox-release-repository"), []byte("example/packages\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const asset = "assistant-sandbox-core-windows-amd64.bundle"
	source, err := bundleReleaseURL(directory, "v0.4.1", asset)
	if err != nil || source != "https://github.com/example/packages/releases/download/v0.4.1/"+asset {
		t.Fatalf("bundle source: %q, %v", source, err)
	}
}

func TestEnsureGuestBundle(t *testing.T) {
	const contents = "guest bundle"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(contents)))
	destination := filepath.Join(t.TempDir(), "bundles", digest+".bundle")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			_, _ = io.WriteString(w, "invalid bundle")
			return
		}
		_, _ = io.WriteString(w, contents)
	}))
	defer server.Close()

	ctx := context.Background()
	err := ensureGuestBundle(ctx, server.URL, digest, destination, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("invalid bundle: %v", err)
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("invalid download left a cache entry: %v", err)
	}
	partials, err := filepath.Glob(filepath.Join(filepath.Dir(destination), ".download-*"))
	if err != nil || len(partials) != 0 {
		t.Fatalf("invalid download left partial files: %v, %v", partials, err)
	}

	results := make(chan error, 2)
	for range 2 {
		go func() {
			results <- ensureGuestBundle(ctx, server.URL, digest, destination, io.Discard)
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	bundle, err := os.ReadFile(destination)
	if err != nil || string(bundle) != contents {
		t.Fatalf("cached bundle contents: %q, %v", bundle, err)
	}
	if requests.Load() != 2 {
		t.Fatalf("got %d requests, want one rejected download and one cached download", requests.Load())
	}
}
