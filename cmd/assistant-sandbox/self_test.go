// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLatestPreviewSkipsStableAndDraftReleases(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `[
			{"tag_name":"v0.4.8","prerelease":false},
			{"tag_name":"v0.4.8-preview.2","prerelease":true,"draft":true},
			{"tag_name":"v0.4.8-preview.1","prerelease":true},
			{"tag_name":"v0.4.7-preview.1","prerelease":true}
		]`)
	}))
	defer server.Close()
	tag, err := latestPreview(t.Context(), server.URL)
	if err != nil || tag != "v0.4.8-preview.1" {
		t.Fatalf("preview tag = %q, err = %v", tag, err)
	}
}

func TestStandaloneUpdateWithCLIOnly(t *testing.T) {
	t.Setenv("ASSISTANT_SANDBOX_RELEASE_REPOSITORY", "")
	directory := t.TempDir()
	assets := t.TempDir()
	asset := fmt.Sprintf("assistant-sandbox-cli-%s-%s", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		asset += ".exe"
	}
	executable := filepath.Join(directory, "cli")
	manifest := filepath.Join(assets, "SHA256SUMS")
	binary := filepath.Join(assets, asset)
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(executable, "old")
	write(binary, "new")
	write(manifest, fmt.Sprintf("%x  %s\r\n", sha256.Sum256([]byte("new")), asset))
	update := func() error {
		return updateStandalone(t.Context(), executable, "", assets, io.Discard, io.Discard)
	}
	if err := update(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(binary); err != nil {
		t.Fatal(err)
	}
	if err := update(); err != nil {
		t.Fatalf("already installed CLI asked for an asset: %v", err)
	}

	write(binary, "corrupt")
	write(manifest, fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte("next")), asset))
	if err := update(); err == nil || !strings.Contains(err.Error(), "SHA-256 verification failed") {
		t.Fatalf("corrupt release: %v", err)
	}
	if contents, err := os.ReadFile(executable); err != nil || string(contents) != "new" {
		t.Fatalf("installed CLI: got %q, %v", contents, err)
	}
}
