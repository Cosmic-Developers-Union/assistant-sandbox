#!/usr/bin/env bash
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

set -euo pipefail

if [[ $# -ne 2 ]]; then
    echo "usage: $0 APT_DIRECTORY CURRENT.deb" >&2
    exit 2
fi

archive=$1
current=$2
name=assistant-sandbox-guest-agent
asset=$name-amd64.deb
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
export GNUPGHOME="$scratch/gnupg"
install -d -m 0700 "$GNUPGHOME"
printf '%s' "${GUEST_APT_PUBLIC_KEY_BASE64:?}" | base64 -d > "$scratch/pinned.gpg"
printf '%s' "${GUEST_APT_SIGNING_SUBKEY:?}" | gpg --batch --import
fingerprint=$(gpg --batch --with-colons --show-keys "$scratch/pinned.gpg" | awk -F: '$1 == "fpr" && !found {print $10; found=1}')

install -d "$archive/pool"
add_package() {
    local package=$1 version
    test "$(dpkg-deb -f "$package" Package)" = "$name"
    test "$(dpkg-deb -f "$package" Architecture)" = amd64
    version=$(dpkg-deb -f "$package" Version)
    case "$version" in *:*) echo "APT package version must not contain an epoch" >&2; return 1 ;; esac
    cp "$package" "$archive/pool/${name}_${version}_amd64.deb"
}

# Keep the pool available to clients holding a previous signed index.
gh api --paginate "repos/$GITHUB_REPOSITORY/releases?per_page=100" > "$scratch/releases"
jq -r --arg asset "$asset" '.[] | select(.draft == false and .prerelease == false)
    | select(any(.assets[]; .name == $asset)) | .tag_name' "$scratch/releases" > "$scratch/tags"
while IFS= read -r tag; do
    mkdir -p "$scratch/previous"
    gh release download "$tag" --repo "$GITHUB_REPOSITORY" --dir "$scratch/previous" --pattern "$asset" --pattern SHA256SUMS
    (cd "$scratch/previous" && awk -v asset="$asset" '$2 == asset {print}' SHA256SUMS | sha256sum --check --strict)
    add_package "$scratch/previous/$asset"
    rm -rf "$scratch/previous"
done < "$scratch/tags"

add_package "$current"
sh tools/release/index-guest-apt.sh "$archive" "$fingerprint"
gpgv --keyring "$scratch/pinned.gpg" "$archive/dists/trixie/InRelease"
# Keep Pages' entry point at the root, with the repository below /apt/.
printf '%s\n' '<!doctype html><title>Assistant Sandbox APT</title><a href="apt/">Assistant Sandbox APT repository</a>' >"$(dirname "$archive")/index.html"
