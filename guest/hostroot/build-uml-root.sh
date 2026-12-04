#!/bin/sh
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

# Regenerate embedded assets on a Debian amd64 build machine.
set -eu

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/assistant-uml-root.XXXXXX")
trap 'rm -rf "$work"' EXIT

sh "$here/build-debian-rootfs.sh" amd64 "$work/debian.tar"
sh "$here/pack-uml-root.sh" "$work/debian.tar" "$work"
