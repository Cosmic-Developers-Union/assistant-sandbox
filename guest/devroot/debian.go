package devroot

import (
	"context"
	"errors"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/errno"
	vmfs "github.com/Cosmic-Developers-Union/assistant-sandbox/vm/fs"
)

// InstallDebian materializes the pinned Debian root for the portable VM.
func InstallDebian(ctx context.Context, root vmfs.System) error {
	image, err := asset("debian-trixie-riscv64.tar.zst")
	if err != nil {
		return err
	}
	for _, directory := range []string{"/bin", "/lib"} {
		if err := root.Remove(ctx, directory); err != nil && !errors.Is(err, errno.NotFound) {
			return err
		}
	}
	if err := extract(ctx, root, image, "/", nil); err != nil {
		return err
	}
	if err := root.Remove(ctx, "/etc/apt/apt.conf.d/docker-clean"); err != nil && !errors.Is(err, errno.NotFound) {
		return err
	}
	const sources = `Types: deb
URIs: http://10.0.2.100/debian
Suites: trixie trixie-updates
Components: main
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg

Types: deb
URIs: http://10.0.2.100/debian-security
Suites: trixie-security
Components: main
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg
`
	if err := writeFile(ctx, root, "/etc/apt/sources.list.d/debian.sources", []byte(sources), 0o644); err != nil {
		return err
	}
	// The portable ABI currently uses a single guest credentials pair. APT
	// runs under the guest account rather than switching effective IDs.
	const aptConfig = `APT::Sandbox::User "root";
Dir::Cache::pkgcache "";
Dir::Cache::srcpkgcache "";
DPkg::Use-Pty "false";
`
	return writeFile(ctx, root, "/etc/apt/apt.conf.d/01assistant", []byte(aptConfig), 0o644)
}
