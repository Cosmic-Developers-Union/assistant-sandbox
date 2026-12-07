#!/bin/sh
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

set -eu

if [ "$#" -ne 2 ]; then
  echo "usage: $0 OUTPUT_DIRECTORY VERSION" >&2
  exit 2
fi

output=$1
version=$2
mkdir -p "$output"
output=$(cd "$output" && pwd)
staging=$(mktemp -d "$output/.release.XXXXXX")
trap 'rm -rf "$staging"' EXIT
binary="$staging/assistant-sandbox-cli-linux-amd64"
bundle="$staging/assistant-sandbox-core-linux-amd64.bundle"
target=linux-release
if [ -n "${ASB_GUEST_BUNDLE_TAG:-}" ]; then
    sh tools/release/download-bundle.sh "${ASB_GUEST_BUNDLE_REPOSITORY:?}" "$ASB_GUEST_BUNDLE_TAG" linux "$bundle"
    target=linux-cli
fi
make "$target" native-go GOOS=linux GOARCH=amd64 VERSION="$version" LINUX_CLI="$binary" LINUX_BUNDLE="$bundle"
core_dir=rust/target/x86_64-unknown-linux-gnu/release
sh tools/release/build-guest-deb.sh "$core_dir/assistant-sandbox-guest-agent" "$version" "$staging/assistant-sandbox-guest-agent-amd64.deb"
cp LICENSE "$staging/LICENSE"
cp internal/installer/install.sh internal/installer/install-windows.ps1 "$staging/"
tar -czf "$staging/assistant-sandbox-go-linux-amd64.tar.gz" LICENSE -C "$core_dir" libassistant_sandbox_go.a
make sdk-packages SDK_OUTPUT="$staging" SDK_PYTHON="${SANDBOX_PACKAGING_PYTHON:-python3}"
go version -m "$binary" > "$staging/SBOM.txt"
zig_lib=$(zig env | sed -n 's/^[[:space:]]*\.lib_dir = "\([^"]*\)",$/\1/p')
{
    printf '\nRust SDK and guest agent dependencies\n'
    "${CARGO:-cargo}" tree --locked --workspace --manifest-path rust/Cargo.toml \
        --target x86_64-unknown-linux-gnu --edges normal
    printf '\nLinux CLI C runtime and unwinder (Zig %s)\n' "$(zig version)"
    cat "$zig_lib/libc/musl/COPYRIGHT" "$zig_lib/libunwind/LICENSE.TXT"
    printf '\nCobra and mousetrap licenses\n'
    cat licenses/spf13-cobra-LICENSE licenses/mousetrap-LICENSE
} >> "$staging/SBOM.txt"
(
  cd "$staging"
  sha256sum assistant-sandbox-cli-linux-amd64 assistant-sandbox-core-linux-amd64.bundle \
      assistant_sandbox-*.whl assistant-sandbox-*.tgz assistant-sandbox-go-linux-amd64.tar.gz \
      assistant-sandbox-guest-agent-amd64.deb install.sh install-windows.ps1 LICENSE SBOM.txt > SHA256SUMS
)
mv -- "$staging"/* "$output/"
