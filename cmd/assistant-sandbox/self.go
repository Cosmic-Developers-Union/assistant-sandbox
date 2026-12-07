// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func newSelfCommand() *cobra.Command {
	parent := &cobra.Command{Use: "self", Short: "Manage the standalone CLI"}
	cmd := &cobra.Command{Use: "update", Aliases: []string{"upgrade"}, Short: "Update the standalone CLI", Args: cobra.NoArgs}
	requested := cmd.Flags().String("version", "", "install a specific GitHub release tag")
	preview := cmd.Flags().Bool("preview", false, "install the latest preview release")
	assets := cmd.Flags().String("asset-dir", "", "use local release assets and SHA256SUMS")
	cmd.MarkFlagsMutuallyExclusive("version", "preview", "asset-dir")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		executable, err := standaloneExecutable()
		if err != nil {
			return err
		}
		tag := *requested
		if *preview {
			repository, err := releaseRepositoryFor(filepath.Dir(executable))
			if err != nil {
				return err
			}
			tag, err = latestPreview(cmd.Context(), "https://api.github.com/repos/"+repository+"/releases?per_page=100")
			if err != nil {
				return err
			}
		}
		return updateStandalone(cmd.Context(), executable, tag, *assets, cmd.OutOrStdout(), cmd.ErrOrStderr())
	}
	parent.AddCommand(cmd)
	return parent
}

func latestPreview(ctx context.Context, endpoint string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", fmt.Errorf("look up preview releases: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("look up preview releases: HTTP %s", response.Status)
	}
	var releases []struct {
		Tag        string `json:"tag_name"`
		Prerelease bool   `json:"prerelease"`
		Draft      bool   `json:"draft"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&releases); err != nil {
		return "", fmt.Errorf("decode preview releases: %w", err)
	}
	for _, release := range releases {
		if release.Prerelease && !release.Draft && releaseTag.MatchString(release.Tag) &&
			strings.Contains(release.Tag, "-preview.") {
			return release.Tag, nil
		}
	}
	return "", errors.New("no published preview release found")
}

func standaloneExecutable() (string, error) {
	executable, err := cliExecutable()
	if err != nil {
		return "", err
	}
	name := "assistant-sandbox"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	marker, err := os.ReadFile(filepath.Join(filepath.Dir(executable), ".assistant-sandbox-install")) //nolint:gosec // Read the marker alongside the running CLI.
	if err != nil || strings.TrimSpace(string(marker)) != "assistant-sandbox standalone v1" || filepath.Base(executable) != name {
		return "", errors.New("self update requires a standalone installer-managed copy; rerun the installer, or update through your package manager or GitHub Releases")
	}
	return executable, nil
}

func updateStandalone(ctx context.Context, executable, tag, assets string, stdout, stderr io.Writer) error {
	directory := filepath.Dir(executable)
	repository, err := releaseRepositoryFor(directory)
	if err != nil {
		return err
	}
	if tag != "" && !releaseTag.MatchString(tag) {
		return fmt.Errorf("invalid release tag %q; expected a tag such as v0.4.3", tag)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	unlock, err := lockFile(ctx, filepath.Join(directory, ".assistant-sandbox-update.lock"))
	if err != nil {
		return fmt.Errorf("lock CLI installation: %w", err)
	}
	defer unlock()

	release := updateAssets{directory: assets, baseURL: releaseDownloadURL(repository, tag), output: stderr}
	manifest, _, err := release.open(ctx, "SHA256SUMS")
	if err != nil {
		return err
	}
	const maxManifestSize = 1 << 20
	checksums, err := io.ReadAll(io.LimitReader(manifest, maxManifestSize+1))
	_ = manifest.Close()
	if err != nil {
		return fmt.Errorf("read SHA256SUMS: %w", err)
	}
	if len(checksums) > maxManifestSize {
		return errors.New("SHA256SUMS is too large")
	}

	asset := fmt.Sprintf("assistant-sandbox-cli-%s-%s", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		asset += ".exe"
	}
	digest, err := cliReleaseChecksum(string(checksums), asset)
	if err != nil {
		return err
	}
	if digest == "" {
		asset = strings.Replace(asset, "-cli-", "-", 1)
		digest, err = cliReleaseChecksum(string(checksums), asset)
		if err != nil {
			return err
		}
		if digest == "" {
			return fmt.Errorf("SHA256SUMS has no entry for %s", asset)
		}
	}

	current, err := os.Open(executable) //nolint:gosec // This is the running executable in its installation directory.
	if err != nil {
		return err
	}
	hash := sha256.New()
	_, err = io.Copy(hash, current)
	_ = current.Close()
	if err != nil {
		return fmt.Errorf("checksum of the installed CLI: %w", err)
	}
	if hex.EncodeToString(hash.Sum(nil)) == digest {
		_, _ = fmt.Fprintln(stdout, "The selected version is already installed.")
		return saveReleaseRepository(directory, repository)
	}

	if err := installUpdatedCLI(ctx, release, asset, digest, executable); err != nil {
		return err
	}
	if err := saveReleaseRepository(directory, repository); err != nil {
		return fmt.Errorf("CLI updated, but could not save the release repository: %w", err)
	}
	_, _ = fmt.Fprintf(stdout, "Updated %s\n", executable)
	return nil
}

type updateAssets struct {
	directory string
	baseURL   string
	output    io.Writer
}

func (a updateAssets) open(ctx context.Context, name string) (io.ReadCloser, int64, error) {
	if a.directory != "" {
		file, err := os.Open(filepath.Join(a.directory, name)) //nolint:gosec // Asset names are fixed by the release protocol.
		if err != nil {
			return nil, -1, fmt.Errorf("open release asset %s: %w", name, err)
		}
		return file, -1, nil
	}
	_, _ = fmt.Fprintf(a.output, "Downloading %s\n", name)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+"/"+name, nil)
	if err != nil {
		return nil, -1, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, -1, fmt.Errorf("download %s: %w", name, err)
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		return nil, -1, fmt.Errorf("download %s: HTTP %s", name, response.Status)
	}
	return response.Body, response.ContentLength, nil
}

func cliReleaseChecksum(manifest, asset string) (string, error) {
	digest := ""
	for line := range strings.SplitSeq(manifest, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.TrimPrefix(fields[1], "*") != asset {
			continue
		}
		if len(fields) != 2 || digest != "" || !validSHA256(fields[0]) {
			return "", fmt.Errorf("SHA256SUMS must have one valid entry for %s", asset)
		}
		digest = strings.ToLower(fields[0])
	}
	return digest, nil
}

func installUpdatedCLI(ctx context.Context, release updateAssets, asset, digest, executable string) error {
	source, total, err := release.open(ctx, asset)
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()
	file, err := os.CreateTemp(filepath.Dir(executable), ".assistant-sandbox-download-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	hash := sha256.New()
	const maxSize = 1 << 30 // Includes legacy releases with an embedded guest image.
	reader := &io.LimitedReader{R: source, N: maxSize + 1}
	writer := io.MultiWriter(file, hash)
	if release.directory == "" {
		progress := &downloadProgress{output: release.output, label: "CLI", total: total, lastUpdate: time.Now()}
		writer = io.MultiWriter(writer, progress)
	}
	_, copyErr := io.Copy(writer, reader)
	if copyErr == nil && reader.N == 0 {
		copyErr = errors.New("CLI download exceeds 1 GiB")
	}
	if copyErr == nil && hex.EncodeToString(hash.Sum(nil)) != digest {
		copyErr = fmt.Errorf("SHA-256 verification failed for %s", asset)
	}
	if copyErr == nil {
		copyErr = errors.Join(file.Chmod(0o755), file.Sync())
	}
	if err := errors.Join(copyErr, file.Close(), ctx.Err()); err != nil {
		return err
	}
	return replaceStandalone(file.Name(), executable)
}

func saveReleaseRepository(directory, repository string) error {
	path := filepath.Join(directory, releaseRepositoryMarker)
	current, err := os.ReadFile(path) //nolint:gosec // Read the installer metadata alongside the running CLI.
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if strings.TrimSpace(string(current)) == repository {
		return nil
	}
	file, err := os.CreateTemp(directory, ".assistant-sandbox-source-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, writeErr := fmt.Fprintln(file, repository)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
