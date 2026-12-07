// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux && amd64

package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
)

func TestGuestSoftwareLayerIsSharedReadOnly(t *testing.T) {
	for _, engine := range []string{"uml", "qemu"} {
		t.Run(engine, func(t *testing.T) {
			if engine == "qemu" {
				if _, err := exec.LookPath("qemu-system-x86_64"); err != nil {
					t.Skip("QEMU unavailable")
				}
			}
			t.Setenv("XDG_CACHE_HOME", t.TempDir())
			ctx := t.Context()
			r, err := baseCLIRuntime(ctx, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			directory, err := imageUpdateDir(r.Bundle)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(directory, 0o700); err != nil {
				t.Fatal(err)
			}
			disk, err := stageUpdateDisk(directory, "")
			if err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			var diagnostics bytes.Buffer
			runGuest := func(r sandbox.Runtime, options sandbox.Options) {
				t.Helper()
				options.Engine = engine
				options.MemoryMiB = 768
				output.Reset()
				diagnostics.Reset()
				code, err := r.Run(ctx, options, nil, &output, &diagnostics)
				if code != 0 || err != nil {
					t.Fatalf("guest command failed (code %d): %v\n%s\n%s", code, err, output.String(), diagnostics.String())
				}
			}
			runGuest(r, sandbox.Options{System: disk, Script: `
set -eu
mkdir -p /tmp/asb-package/DEBIAN /tmp/asb-package/usr/share
mkdir -p /tmp/asb-package/usr/lib/assistant-sandbox
cp /run/assistant-sandbox/agent /tmp/asb-package/usr/lib/assistant-sandbox/guest-agent
printf 'agent from update layer\n' >>/tmp/asb-package/usr/lib/assistant-sandbox/guest-agent
printf 'Package: asb-layer-test\nVersion: 1\nArchitecture: all\nMaintainer: Tests <test@example.invalid>\nDescription: Layer test\n' >/tmp/asb-package/DEBIAN/control
printf 'updated\n' >/tmp/asb-package/usr/share/asb-layer-test
dpkg-deb --build /tmp/asb-package /tmp/asb-layer-test.deb
apt-get -y install /tmp/asb-layer-test.deb
test -e /etc/debian_version
rm /etc/debian_version
`})
			if err := activateImageUpdate(directory, imageUpdate{Disk: filepath.Base(disk)}); err != nil {
				t.Fatal(err)
			}
			updated, err := cliRuntime(ctx, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			runGuest(updated, sandbox.Options{Script: `
set -eu
test "$(dpkg-query -W -f='${Version}' asb-layer-test)" = 1
test "$(cat /usr/share/asb-layer-test)" = updated
test ! -e /etc/debian_version
cmp /run/assistant-sandbox/agent /usr/lib/assistant-sandbox/guest-agent
printf 'session only\n' >/usr/share/asb-layer-test
`})
			runGuest(updated, sandbox.Options{Script: `test "$(cat /usr/share/asb-layer-test)" = updated`})
			runGuest(r, sandbox.Options{Script: `test -e /etc/debian_version && test ! -e /usr/share/asb-layer-test`})
		})
	}
}
