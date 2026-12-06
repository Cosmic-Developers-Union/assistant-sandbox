#!/bin/sh
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

set -eu

if [ "$#" -ne 2 ]; then
  echo "usage: $0 DOWNLOAD_DIRECTORY VERSION" >&2
  exit 2
fi

directory=$1
version=$2
cd "$directory"

for asset in \
  assistant-sandbox-linux-amd64 \
  assistant-sandbox-core-linux-amd64.bundle \
  assistant-sandbox-go-linux-amd64.tar.gz \
  assistant_sandbox-*.whl \
  assistant-sandbox-*.tgz \
  install.sh \
  install-windows.ps1 \
  LICENSE \
  SBOM.txt \
  SHA256SUMS; do
  test -s "$asset"
  if [ "$asset" != SHA256SUMS ]; then
    grep -F " $asset" SHA256SUMS >/dev/null
  fi
done

sha256sum -c SHA256SUMS
grep -q 'assistant-sandbox' SBOM.txt

tar -tzf assistant-sandbox-go-linux-amd64.tar.gz | grep -x libassistant_sandbox_go.a
file assistant-sandbox-linux-amd64 | grep -F 'ELF 64-bit LSB executable, x86-64'
if [ -f assistant-sandbox-windows-amd64.exe ]; then
  grep -F '  assistant-sandbox-windows-amd64.exe' SHA256SUMS >/dev/null
  file assistant-sandbox-windows-amd64.exe | grep -E 'PE32\+ executable.*x86-64'
fi

chmod a+x assistant-sandbox-linux-amd64
actual=$(PATH=/nonexistent ./assistant-sandbox-linux-amd64 --version)
test "$actual" = "assistant-sandbox $version"
PATH=/nonexistent ./assistant-sandbox-linux-amd64 doctor --memory 768m --dir "$PWD"
install_stage=$(mktemp -d)
trap 'rm -rf "$install_stage"' EXIT
ASSISTANT_SANDBOX_INSTALL_DIR="$install_stage/bin" ASSISTANT_SANDBOX_NO_MODIFY_PATH=1 \
  sh ./install.sh --asset-dir "$PWD"
installed="$install_stage/bin/assistant-sandbox"
cp "$installed" "$installed.previous"
printf 'previous fixture' >> "$installed.previous"
mv -f "$installed.previous" "$installed"
"$installed" self update --asset-dir "$PWD"
cmp "$installed" assistant-sandbox-linux-amd64
actual=$(PATH=/nonexistent ./assistant-sandbox-linux-amd64 exec 'printf sdk-ok')
test "$actual" = sdk-ok
actual=$(ASSISTANT_SANDBOX_BUNDLE="$PWD/assistant-sandbox-core-linux-amd64.bundle" \
    PATH=/nonexistent ./assistant-sandbox-linux-amd64 exec 'printf core-ok')
test "$actual" = core-ok
echo "release download verification passed: $version"
