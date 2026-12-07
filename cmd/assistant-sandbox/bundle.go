// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
	"github.com/gofrs/flock"
)

// Split release builds set this to the SHA-256 of their default guest bundle.
var bundleDigest string

const releaseRepositoryMarker = ".assistant-sandbox-release-repository"

var releaseRepository = regexp.MustCompile(`^[a-zA-Z0-9-]+/[a-zA-Z0-9_.-]+$`)
var releaseTag = regexp.MustCompile(`^v[0-9][a-zA-Z0-9.+-]*$`)

func cliRuntime(ctx context.Context, stderr io.Writer) (sandbox.Runtime, error) {
	r, err := baseCLIRuntime(ctx, stderr)
	if err != nil {
		return r, err
	}
	directory, err := imageUpdateDir(r.Bundle)
	if err != nil {
		return r, err
	}
	current, err := readImageUpdate(directory)
	if current.Disk != "" {
		r.UpdateLayer = filepath.Join(directory, current.Disk)
	}
	return r, err
}

func baseCLIRuntime(ctx context.Context, stderr io.Writer) (sandbox.Runtime, error) {
	if bundle := os.Getenv("ASSISTANT_SANDBOX_BUNDLE"); bundle != "" {
		return sandbox.Runtime{Bundle: bundle}, nil
	}
	executable, err := cliExecutable()
	if err != nil {
		return sandbox.Runtime{}, err
	}
	// Developer and older portable builds still carry their own image.
	if bundleDigest == "" {
		return sandbox.Runtime{Bundle: executable}, nil
	}
	directory := filepath.Dir(executable)
	asset := bundleAsset()
	for _, candidate := range []string{
		filepath.Join(legacyBundleDir(directory), bundleDigest+".bundle"),
		filepath.Join(directory, asset),
	} {
		found, err := regularBundle(candidate)
		if err != nil {
			return sandbox.Runtime{}, err
		}
		if found {
			return sandbox.Runtime{Bundle: candidate}, nil
		}
	}
	path, err := pullBundle(ctx, directory, stderr)
	if err != nil {
		return sandbox.Runtime{}, fmt.Errorf("prepare guest bundle: %w. For offline use, put %s beside the CLI or set ASSISTANT_SANDBOX_BUNDLE", err, asset)
	}
	return sandbox.Runtime{Bundle: path}, nil
}

func cliExecutable() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(path)
}

func bundleAsset() string {
	return fmt.Sprintf("assistant-sandbox-core-%s-%s.bundle", runtime.GOOS, runtime.GOARCH)
}

func legacyBundleDir(executableDir string) string {
	return filepath.Join(executableDir, ".assistant-sandbox-bundles")
}

func bundleCacheDir() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("locate guest bundle cache: %w", err)
	}
	return filepath.Join(cache, "assistant-sandbox", "bundles"), nil
}

func pullBundle(ctx context.Context, executableDir string, stderr io.Writer) (string, error) {
	file := bundleDigest + ".bundle"
	legacy := filepath.Join(legacyBundleDir(executableDir), file)
	if found, err := regularBundle(legacy); err != nil || found {
		return legacy, err
	}
	cache, err := bundleCacheDir()
	if err != nil {
		return "", err
	}
	destination := filepath.Join(cache, file)
	if found, err := regularBundle(destination); err != nil || found {
		return destination, err
	}
	source, err := bundleReleaseURL(executableDir, version, bundleAsset())
	if err == nil {
		err = ensureGuestBundle(ctx, source, bundleDigest, destination, stderr)
	}
	return destination, err
}

func regularBundle(path string) (bool, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil && info.Mode().IsRegular(), err
}

func validSHA256(digest string) bool {
	if len(digest) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

func bundleReleaseURL(directory, tag, asset string) (string, error) {
	if !releaseTag.MatchString(tag) {
		return "", fmt.Errorf("build %q has no GitHub release tag", tag)
	}
	repository, err := releaseRepositoryFor(directory)
	if err != nil {
		return "", err
	}
	return releaseDownloadURL(repository, tag) + "/" + asset, nil
}

func releaseRepositoryFor(directory string) (string, error) {
	repository := os.Getenv("ASSISTANT_SANDBOX_RELEASE_REPOSITORY")
	if repository == "" {
		path := filepath.Join(directory, releaseRepositoryMarker)
		origin, err := os.ReadFile(path) //nolint:gosec // Installer metadata beside the running executable.
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		repository = strings.TrimSpace(string(origin))
	}
	if repository == "" {
		repository = "Cosmic-Developers-Union/assistant-sandbox"
	}
	if !releaseRepository.MatchString(repository) {
		return "", errors.New("expected a GitHub release repository as OWNER/REPO")
	}
	return repository, nil
}

func releaseDownloadURL(repository, tag string) string {
	base := "https://github.com/" + repository + "/releases/"
	if tag == "" {
		return base + "latest/download"
	}
	return base + "download/" + url.PathEscape(tag)
}

func ensureGuestBundle(ctx context.Context, source, digest, destination string, stderr io.Writer) error {
	directory := filepath.Dir(destination)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	unlock, err := lockFile(ctx, destination+".lock")
	if err != nil {
		return err
	}
	defer unlock()
	if found, err := regularBundle(destination); err != nil || found {
		return err
	}

	file, err := os.CreateTemp(directory, ".download-*")
	if err != nil {
		return err
	}
	defer func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}()
	hash := sha256.New()
	writer := io.MultiWriter(file, hash)
	size, err := downloadFullBundle(ctx, source, writer, stderr)
	if err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != digest {
		return errors.New("downloaded bundle failed SHA-256 verification")
	}
	if err := errors.Join(file.Sync(), file.Close(), ctx.Err()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), destination); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stderr, "Guest bundle ready (%.1f MiB).\n", float64(size)/(1<<20))
	return nil
}

func downloadFullBundle(ctx context.Context, source string, writer, stderr io.Writer) (int64, error) {
	_, _ = fmt.Fprintf(stderr, "Downloading guest bundle from %s\n", source)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return 0, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("bundle download returned HTTP %s", response.Status)
	}
	progress := downloadProgress{output: stderr, label: "Guest bundle", total: response.ContentLength, lastUpdate: time.Now()}
	return io.Copy(io.MultiWriter(writer, &progress), response.Body)
}

func lockFile(ctx context.Context, path string) (func(), error) {
	lock := flock.New(path, flock.SetPermissions(0o600))
	unlock := func() { _ = lock.Close() }
	if _, err := lock.TryLockContext(ctx, 250*time.Millisecond); err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

type downloadProgress struct {
	output          io.Writer
	label           string
	total, received int64
	lastUpdate      time.Time
}

func (p *downloadProgress) Write(data []byte) (int, error) {
	p.received += int64(len(data))
	if time.Since(p.lastUpdate) >= time.Second {
		p.lastUpdate = time.Now()
		if p.total > 0 {
			_, _ = fmt.Fprintf(p.output, "%s: %.1f / %.1f MiB (%.0f%%)\n", p.label,
				float64(p.received)/(1<<20), float64(p.total)/(1<<20), 100*float64(p.received)/float64(p.total))
		} else {
			_, _ = fmt.Fprintf(p.output, "%s: %.1f MiB downloaded\n", p.label, float64(p.received)/(1<<20))
		}
	}
	return len(data), nil
}
