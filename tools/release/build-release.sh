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
binary="$staging/assistant-sandbox-linux-amd64"
make build GOOS=linux GOARCH=amd64 VERSION="$version" CLI_OUTPUT="$binary"
core_dir=rust/target/x86_64-unknown-linux-gnu/release
python3 tools/pack-bundle.py "$staging/assistant-sandbox-core-linux-amd64.bundle" \
    "$core_dir/assistant-sandbox-guest-agent"
cp LICENSE "$staging/LICENSE"
cp internal/installer/install.sh internal/installer/install-windows.ps1 "$staging/"
tar -czf "$staging/assistant-sandbox-go-linux-amd64.tar.gz" LICENSE -C "$core_dir" libassistant_sandbox_go.a
make sdk-packages SDK_OUTPUT="$staging" SDK_PYTHON="${SANDBOX_PACKAGING_PYTHON:-python3}"
go version -m "$binary" > "$staging/SBOM.txt"
{
    printf '\nRust SDK and guest agent dependencies\n'
    "${CARGO:-cargo}" tree --locked --workspace --manifest-path rust/Cargo.toml \
        --target x86_64-unknown-linux-gnu --edges normal
} >> "$staging/SBOM.txt"
(
  cd "$staging"
  sha256sum assistant-sandbox-linux-amd64 assistant-sandbox-core-linux-amd64.bundle \
      assistant_sandbox-*.whl assistant-sandbox-*.tgz assistant-sandbox-go-linux-amd64.tar.gz \
      install.sh install-windows.ps1 LICENSE SBOM.txt > SHA256SUMS
)
mv -- "$staging"/* "$output/"
