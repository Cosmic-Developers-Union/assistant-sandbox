#!/bin/sh
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

set -eu

if [ "$#" -ne 4 ]; then
  echo "usage: $0 OWNER/REPO VERSION PLATFORM OUTPUT" >&2
  exit 2
fi
case "$3" in
  linux|windows) ;;
  *) echo "unsupported bundle platform: $3" >&2; exit 2 ;;
esac
asset=assistant-sandbox-core-$3-amd64.bundle
mkdir -p "$(dirname "$4")"
stage=$(mktemp -d "$(dirname "$4")/.bundle.XXXXXX")
trap 'rm -rf "$stage"' EXIT
gh release download "$2" --repo "$1" --dir "$stage" --pattern "$asset" --pattern SHA256SUMS
expected=$(awk -v asset="$asset" '
  $2 == asset { count++; if (length($1) == 64 && $1 !~ /[^0-9a-fA-F]/) hash = $1 }
  END { if (count != 1 || hash == "") exit 1; print hash }
' "$stage/SHA256SUMS")
(cd "$stage" && printf '%s  %s\n' "$expected" "$asset" | sha256sum --check)
mv -f "$stage/$asset" "$4"
