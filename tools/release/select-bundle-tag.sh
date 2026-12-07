#!/bin/sh
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

set -eu

if [ "$#" -ne 2 ]; then
  echo "usage: $0 OWNER/REPO CURRENT_TAG" >&2
  exit 2
fi
if [ -n "${GUEST_BUNDLE_RELEASE_TAG:-}" ]; then
  printf '%s\n' "$GUEST_BUNDLE_RELEASE_TAG"
  exit 0
fi
if [ "${REFRESH_GUEST_BUNDLE:-}" = true ]; then
  exit 0
fi

# Start with a fresh base for the first release that publishes an APT package.
previous=$(gh release view --repo "$1" --json tagName,assets,isDraft,isPrerelease --jq '
  select((.isDraft or .isPrerelease) | not)
  | select([.assets[].name] | index("SHA256SUMS") != null and
      index("assistant-sandbox-guest-agent-amd64.deb") != null and
      index("assistant-sandbox-engine-qemu-windows-amd64.tar.gz") != null and
      index("assistant-sandbox-core-linux-amd64.bundle") != null and
      index("assistant-sandbox-core-windows-amd64.bundle") != null)
  | .tagName') || exit 0
[ -n "$previous" ] && [ "$previous" != "$2" ] || exit 0
git merge-base --is-ancestor "refs/tags/$previous" "refs/tags/$2" || exit 0

# Watch guest inputs and archive layout. Host CLI and SDK source changes are
# independent of the Debian filesystem, kernels, and Windows QEMU. Guest
# agent changes ship as a Debian package. Refresh the bundle explicitly if
# the embedded agent must change to boot the guest or initialize its relays.
git diff --quiet "refs/tags/$previous" "refs/tags/$2" -- \
    Makefile .cargo rust-toolchain rust-toolchain.toml guest/hostroot filesystem/qcowfs internal/third_party/qcow2lib go.mod go.sum \
    rust/protocol tools/pack-bundle.py || exit 0

stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
for revision in previous current; do
    ref=$previous
    if [ "$revision" = current ]; then ref=$2; fi
    git show "refs/tags/$ref:rust/Cargo.toml" >"$stage/$revision.toml"
    git show "refs/tags/$ref:rust/Cargo.lock" >"$stage/$revision.lock"
    # Ignore the release version alone, while retaining dependency and profile changes.
    sed -i '/^\[workspace.package\]/,/^\[/{/^version = /d;}' "$stage/$revision.toml"
    awk '
        /^\[\[package\]\]/ { local_package = 0 }
        /^name = "assistant-sandbox-/ { local_package = 1 }
        local_package && /^version = / { next }
        { print }
    ' "$stage/$revision.lock" >"$stage/$revision.dependencies"
done
cmp -s "$stage/previous.toml" "$stage/current.toml" || exit 0
cmp -s "$stage/previous.dependencies" "$stage/current.dependencies" || exit 0
printf '%s\n' "$previous"
