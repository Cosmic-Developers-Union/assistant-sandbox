#!/bin/sh
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

set -eu

if [ "$#" -ne 3 ]; then
    echo "usage: $0 GUEST_AGENT RELEASE_VERSION OUTPUT.deb" >&2
    exit 2
fi

version=${2#v}
case "$version" in
    *-*) version=${version%%-*}~${version#*-} ;;
esac
dpkg --validate-version "$version"
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
install -D -m 0755 "$1" "$stage/usr/lib/assistant-sandbox/guest-agent"
mkdir -p "$stage/DEBIAN"
cat >"$stage/DEBIAN/control" <<CONTROL
Package: assistant-sandbox-guest-agent
Version: $version
Architecture: amd64
Section: utils
Priority: optional
Maintainer: Cosmic Developers Union <https://github.com/Cosmic-Developers-Union>
Description: Assistant Sandbox guest agent for Debian trixie
 Provides shell, desktop, workspace and package relay services inside the guest.
CONTROL
dpkg-deb --root-owner-group --build "$stage" "$3"
