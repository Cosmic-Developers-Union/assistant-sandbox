// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
	"github.com/spf13/cobra"
)

const guestSuite = "trixie"

// Release builds with a hosted APT repository pin its public key in the CLI.
var guestAPTSrc, guestAPTKey string

var updateGeneration = regexp.MustCompile(`^layer-[0-9]+\.qcow2$`)

type imageUpdate struct {
	Disk   string `json:"disk"`
	Source string `json:"source,omitempty"`
}

func newImageUpdateCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use: "update", Aliases: []string{"upgrade"},
		Short: "Install APT updates in the shared guest software layer", Args: cobra.NoArgs,
	}
	source := cmd.Flags().String("source", "", "HTTPS URL of the signed guest APT repository")
	keyring := cmd.Flags().String("keyring", "", "Public APT keyring (.gpg or .asc) for --source")
	debian := cmd.Flags().Bool("debian", false, "Also apply available Debian package updates")
	engine := cmd.Flags().String("engine", "auto", "Guest engine for package maintenance")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		if (*source == "") != (*keyring == "") {
			return errors.New("--source and --keyring must be provided together")
		}
		return updateGuestImage(cmd, *source, *keyring, *engine, *debian)
	}
	return cmd
}

func imageUpdateDir(bundle string) (string, error) {
	cache, err := bundleCacheDir()
	if err != nil {
		return "", err
	}
	id := bundleDigest
	if id == "" || filepath.Base(bundle) != id+".bundle" || os.Getenv("ASSISTANT_SANDBOX_BUNDLE") != "" {
		absolute, err := filepath.Abs(bundle)
		if err != nil {
			return "", err
		}
		info, err := os.Stat(absolute)
		if err != nil {
			return "", err
		}
		// Unmanaged bundles have no pinned digest. Scope the layer to the local
		// artifact and invalidate it when the artifact is replaced.
		id = fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s\n%d\n%d", absolute, info.Size(), info.ModTime().UnixNano())))
	}
	return filepath.Join(filepath.Dir(cache), "updates", guestSuite, id), nil
}

func readImageUpdate(directory string) (imageUpdate, error) {
	data, err := os.ReadFile(filepath.Join(directory, "current.json")) //nolint:gosec // Private image state.
	if errors.Is(err, os.ErrNotExist) {
		return imageUpdate{}, nil
	}
	if err != nil {
		return imageUpdate{}, err
	}
	var current imageUpdate
	if err := json.Unmarshal(data, &current); err != nil {
		return imageUpdate{}, err
	}
	if !updateGeneration.MatchString(current.Disk) {
		return imageUpdate{}, errors.New("invalid guest update layer name")
	}
	return current, nil
}

func updateSourceHost(source string) (string, error) {
	repository, err := url.Parse(source)
	if err != nil || repository.Scheme != "https" || repository.Hostname() == "" ||
		repository.User != nil || repository.ForceQuery || repository.RawQuery != "" ||
		repository.Fragment != "" || strings.ContainsAny(source, " \t\r\n") {
		return "", errors.New("the APT repository must be an HTTPS URL without credentials, a query or a fragment")
	}
	return repository.Host, nil
}

func updateGuestImage(cmd *cobra.Command, source, keyring, engine string, debian bool) error {
	ctx := cmd.Context()
	output, diagnostics := cmd.OutOrStdout(), cmd.ErrOrStderr()
	var key []byte
	if source != "" {
		if _, err := updateSourceHost(source); err != nil {
			return err
		}
		var err error
		key, err = os.ReadFile(keyring) //nolint:gosec // Explicit user-supplied public keyring.
		if err != nil {
			return err
		}
	}
	r, err := baseCLIRuntime(ctx, diagnostics)
	if err != nil {
		return err
	}
	directory, err := imageUpdateDir(r.Bundle)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	unlock, err := lockFile(ctx, filepath.Join(directory, "update.lock"))
	if err != nil {
		return err
	}
	defer unlock()
	current, err := readImageUpdate(directory)
	if err != nil {
		return err
	}
	if current.Source == "" && source == "" && guestAPTSrc != "" {
		source = guestAPTSrc
		key, err = base64.StdEncoding.DecodeString(guestAPTKey)
		if err != nil {
			return fmt.Errorf("decode the release APT keyring: %w", err)
		}
	}
	repository := current.Source
	var setup string
	if source != "" {
		repository = source
		setup, err = aptSourceSetup(source, key)
		if err != nil {
			return err
		}
	}
	if repository == "" && !debian {
		return errors.New("configure the signed guest APT repository with --source and --keyring, or use --debian")
	}
	var egress []string
	if repository != "" {
		host, err := updateSourceHost(repository)
		if err != nil {
			return err
		}
		egress = append(egress, host)
	}

	next, err := stageUpdateDisk(directory, current.Disk)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(next)
		}
	}()

	script := "set -eu\n. /etc/os-release\n[ \"$VERSION_CODENAME\" = " + guestSuite + " ] || { echo 'Unexpected Debian suite' >&2; exit 1; }\n" +
		setup
	if debian {
		script += writeGuestFile("/etc/apt/sources.list.d/assistant-sandbox-debian.sources", []byte(debianUpdateSources))
	}
	script += "before=$(sha256sum /var/lib/dpkg/status)\n" +
		"refresh() { apt-get -o APT::Update::Error-Mode=any -o Acquire::Languages=none \"$@\" update; }\n"
	if debian {
		script += "refresh\n"
	} else {
		script += "refresh -o Dir::Etc::sourcelist=/etc/apt/sources.list.d/assistant-sandbox.sources " +
			"-o Dir::Etc::sourceparts=- -o APT::Get::List-Cleanup=false\n" +
			"apt-get -s --no-install-recommends install assistant-sandbox-guest-agent/" + guestSuite +
			" >/dev/null 2>&1 || refresh\n"
	}
	if repository != "" {
		script += "apt-get -y --no-install-recommends install assistant-sandbox-guest-agent/" + guestSuite + "\n"
	}
	if debian {
		script += "apt-get -y --with-new-pkgs upgrade\n"
	}
	if current.Disk != "" && setup == "" {
		script += "[ \"$before\" != \"$(sha256sum /var/lib/dpkg/status)\" ] || exit 10\n"
	}
	script += "/run/assistant-sandbox/busybox sync\n"
	code, err := r.Run(ctx, sandbox.Options{Engine: engine, System: next, Script: script,
		AllowEgress: egress}, nil, output, diagnostics)
	if err != nil {
		return fmt.Errorf("update guest packages: %w", err)
	}
	if code == 10 {
		_, err := fmt.Fprintln(output, "Guest packages are up to date.")
		return err
	}
	if code != 0 {
		return fmt.Errorf("APT maintenance guest exited with status %d", code)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := activateImageUpdate(directory, imageUpdate{Disk: filepath.Base(next), Source: repository}); err != nil {
		return err
	}
	committed = true
	_, err = fmt.Fprintln(output, "Guest software layer updated.")
	return err
}

const debianUpdateSources = `Types: deb
URIs: http://deb.debian.org/debian
Suites: trixie-updates
Components: main
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg

Types: deb
URIs: http://deb.debian.org/debian-security
Suites: trixie-security
Components: main
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg
`

func aptSourceSetup(source string, key []byte) (string, error) {
	if len(key) == 0 || len(key) > 24<<10 {
		return "", errors.New("the public APT keyring must be between 1 byte and 24 KiB")
	}
	extension := ".gpg"
	if bytes.HasPrefix(key, []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----")) {
		extension = ".asc"
	}
	keyPath := "/etc/apt/keyrings/assistant-sandbox" + extension
	entry := fmt.Sprintf("Types: deb\nURIs: %s\nSuites: %s\nComponents: main\nSigned-By: %s\n",
		source, guestSuite, keyPath)
	repository, err := url.Parse(source)
	if err != nil {
		return "", err
	}
	pin := fmt.Sprintf("Package: assistant-sandbox-guest-agent\nPin: origin %q\nPin-Priority: 500\n\n"+
		"Package: assistant-sandbox-guest-agent\nPin: version *\nPin-Priority: -1\n\n"+
		"Package: *\nPin: origin %q\nPin-Priority: -1\n", repository.Hostname(), repository.Hostname())
	return "install -d -m 0755 /etc/apt/keyrings\n" +
		writeGuestFile(keyPath, key) +
		writeGuestFile("/etc/apt/sources.list.d/assistant-sandbox.sources", []byte(entry)) +
		writeGuestFile("/etc/apt/preferences.d/assistant-sandbox", []byte(pin)), nil
}

func writeGuestFile(path string, data []byte) string {
	return fmt.Sprintf("printf '%%s' '%s' | base64 -d > %s\nchmod 0644 %s\n",
		base64.StdEncoding.EncodeToString(data), path, path)
}

func stageUpdateDisk(directory, previous string) (string, error) {
	file, err := os.CreateTemp(directory, "layer-*.qcow2")
	if err != nil {
		return "", err
	}
	name := file.Name()
	if previous == "" {
		// The runtime creates the first image from the bundle's system disk seed.
		return name, errors.Join(file.Close(), os.Remove(name))
	}
	old, err := os.Open(filepath.Join(directory, previous)) //nolint:gosec // Validated generation name.
	if err == nil {
		_, err = io.Copy(file, old)
		err = errors.Join(err, old.Close())
	}
	if err := errors.Join(err, file.Close()); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

func activateImageUpdate(directory string, update imageUpdate) error {
	file, err := os.CreateTemp(directory, ".current-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	err = json.NewEncoder(file).Encode(update)
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(directory, "current.json"))
}
