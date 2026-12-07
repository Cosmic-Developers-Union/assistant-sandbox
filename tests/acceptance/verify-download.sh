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
  assistant-sandbox-cli-linux-amd64 \
  assistant-sandbox-core-linux-amd64.bundle \
  assistant-sandbox-guest-agent-amd64.deb \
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
test "$(dpkg-deb -f assistant-sandbox-guest-agent-amd64.deb Package)" = assistant-sandbox-guest-agent
test "$(dpkg-deb -f assistant-sandbox-guest-agent-amd64.deb Architecture)" = amd64

tar -tzf assistant-sandbox-go-linux-amd64.tar.gz | grep -x libassistant_sandbox_go.a
cli=assistant-sandbox-cli-linux-amd64
bundle=assistant-sandbox-core-linux-amd64.bundle
file "$cli" | grep -F 'ELF 64-bit LSB executable, x86-64'
elf_metadata=$(LC_ALL=C readelf -lW -dW "$cli")
if printf '%s\n' "$elf_metadata" | grep -Eq '^[[:space:]]+INTERP[[:space:]]|\(NEEDED\)'; then
  echo 'Linux CLI must run without a dynamic loader or shared libraries' >&2
  exit 1
fi
test "$(stat -c %s "$cli")" -lt "$(stat -c %s "$bundle")"
if [ -f assistant-sandbox-cli-windows-amd64.exe ]; then
  windows_cli=assistant-sandbox-cli-windows-amd64.exe
  windows_bundle=assistant-sandbox-core-windows-amd64.bundle
  windows_engine=assistant-sandbox-engine-qemu-windows-amd64.tar.gz
  grep -F "  $windows_cli" SHA256SUMS >/dev/null
  grep -F "  $windows_bundle" SHA256SUMS >/dev/null
  grep -F "  $windows_engine" SHA256SUMS >/dev/null
  tar -tzf "$windows_engine" | grep -Fx qemu-system-x86_64.exe
  file "$windows_cli" | grep -E 'PE32\+ executable.*x86-64'
  test "$(stat -c %s "$windows_cli")" -lt "$(stat -c %s "$windows_bundle")"
fi

chmod a+x "$cli"
actual=$(PATH=/nonexistent "./$cli" --version)
test "$actual" = "assistant-sandbox $version"
PATH=/nonexistent "./$cli" doctor --memory 768m --dir "$PWD"
guest_libc=$(PATH=/nonexistent "./$cli" --memory 768m -c 'getconf GNU_LIBC_VERSION')
case "$guest_libc" in
  'glibc '*) printf 'Guest libc: %s\n' "$guest_libc" ;;
  *) echo "Expected glibc in the Debian guest, got: $guest_libc" >&2; exit 1 ;;
esac
install_stage=$(mktemp -d)
trap 'rm -rf "$install_stage"' EXIT
installed="$install_stage/bin/assistant-sandbox"
mkdir "$install_stage/cli-assets"
cp "$cli" SHA256SUMS "$install_stage/cli-assets/"
ASSISTANT_SANDBOX_INSTALL_DIR="$install_stage/bin" ASSISTANT_SANDBOX_NO_MODIFY_PATH=1 \
  sh ./install.sh --asset-dir "$install_stage/cli-assets"
test ! -e "$install_stage/bin/.assistant-sandbox-bundles"
cp "$installed" "$installed.previous"
printf 'previous fixture' >> "$installed.previous"
mv -f "$installed.previous" "$installed"
"$installed" self update --asset-dir "$install_stage/cli-assets"
cmp "$installed" "$cli"
test ! -e "$install_stage/bin/.assistant-sandbox-bundles"
ln -s "$PWD/$bundle" "$install_stage/bin/$bundle"
actual=$(PATH=/nonexistent "$installed" exec 'printf sdk-ok')
test "$actual" = sdk-ok
actual=$(ASSISTANT_SANDBOX_BUNDLE="$PWD/assistant-sandbox-core-linux-amd64.bundle" \
    PATH=/nonexistent "./$cli" exec 'printf core-ok')
test "$actual" = core-ok
echo "release download verification passed: $version"
