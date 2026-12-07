#!/bin/sh
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

set -eu

if [ "$#" -ne 3 ] || [ "$1" = "$2" ]; then
  echo "usage: $0 SOURCE_OWNER/REPO PACKAGE_OWNER/REPO VERSION" >&2
  exit 2
fi
source=$1
destination=$2
version=$3
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
if [ -n "${SOURCE_RELEASE_TOKEN:-}" ]; then
  GH_TOKEN=$SOURCE_RELEASE_TOKEN gh release download "$version" --repo "$source" --dir "$stage"
else
  gh release download "$version" --repo "$source" --dir "$stage"
fi

cd "$stage"
awk 'NF != 2 || length($1) != 64 || $1 ~ /[^0-9a-fA-F]/ || $2 !~ /^[0-9a-zA-Z][0-9a-zA-Z_.-]+$/ { bad = 1 }
  END { if (!NR || bad) exit 1 }' SHA256SUMS
sha256sum --check --strict SHA256SUMS
for required in install.sh install-windows.ps1 assistant-sandbox-cli-linux-amd64 assistant-sandbox-cli-windows-amd64.exe \
  assistant-sandbox-core-linux-amd64.bundle assistant-sandbox-core-windows-amd64.bundle \
  assistant-sandbox-engine-qemu-windows-amd64.tar.gz; do
  awk -v asset="$required" '$2 == asset { count++ } END { if (count != 1) exit 1 }' SHA256SUMS
done
set -- SHA256SUMS
while read -r _ name; do
  set -- "$@" "$name"
done < SHA256SUMS

releases=$(gh api --paginate "repos/$destination/releases?per_page=100" |
  jq -sc --arg version "$version" 'map(.[]) | map(select(.tag_name == $version))')
case "$releases" in
  '[]')
    gh release create "$version" "$@" --repo "$destination" --draft --title "Assistant Sandbox $version" \
      --notes "Verified packages from https://github.com/$source/releases/tag/$version"
    ;;
  *)
    printf '%s\n' "$releases" | jq -e 'length == 1' >/dev/null || {
      echo "Package release $version is ambiguous." >&2
      exit 1
    }
    if ! printf '%s\n' "$releases" | jq -e '.[0].draft' >/dev/null; then
      mkdir published
      gh release download "$version" --repo "$destination" --pattern SHA256SUMS --dir published
      cmp SHA256SUMS published/SHA256SUMS
      printf 'Package release %s is already published.\n' "$version"
      exit 0
    fi
    gh release upload "$version" "$@" --repo "$destination" --clobber
    ;;
esac
gh release edit "$version" --repo "$destination" --draft=false
