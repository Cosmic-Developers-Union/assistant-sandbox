// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImagesCommandsUseManagedCache(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("LOCALAPPDATA", cache)
	t.Setenv("HOME", cache)
	t.Setenv("home", cache)
	directory, err := bundleCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("a", 64)
	image := filepath.Join(directory, digest+".bundle")
	sidecar := filepath.Join(directory, bundleAsset())
	for _, path := range []string{image, sidecar} {
		if err := os.WriteFile(path, []byte("test bundle"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var output bytes.Buffer
	code, err := run(t.Context(), []string{"images", "list"}, strings.NewReader(""), &output, io.Discard)
	if err != nil || code != 0 || !strings.Contains(output.String(), image) || strings.Contains(output.String(), sidecar) {
		t.Fatalf("images list: status %d, error %v, output %q", code, err, output.String())
	}
	code, err = run(t.Context(), []string{"images", "rm", digest}, strings.NewReader(""), io.Discard, io.Discard)
	if err != nil || code != 0 {
		t.Fatalf("images rm: status %d, error %v", code, err)
	}
	if _, err := os.Stat(image); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("managed image was not removed: %v", err)
	}
	if _, err := os.Stat(sidecar); err != nil {
		t.Fatalf("sidecar image was removed: %v", err)
	}
}
