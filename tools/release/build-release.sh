#!/bin/sh
set -eu

if [ "$#" -ne 2 ]; then
  echo "usage: $0 OUTPUT_DIRECTORY VERSION" >&2
  exit 2
fi

output=$1
version=$2
mkdir -p "$output"
output=$(cd "$output" && pwd)
binary="$output/assistant-sandbox-linux-amd64"
make build GOOS=linux GOARCH=amd64 VERSION="$version" CLI_OUTPUT="$binary"
staging=$(mktemp -d "$output/.sdk.XXXXXX")
trap 'rm -rf "$staging"' EXIT
core_dir=rust/target/x86_64-unknown-linux-gnu/release
python3 tools/pack-bundle.py "$staging/assistant-sandbox-core-linux-amd64.bundle" \
    "$core_dir/assistant-sandbox-core" "$core_dir/assistant-sandbox-guest-agent"
"${SANDBOX_PACKAGING_PYTHON:-python3}" -m pip wheel --no-deps --wheel-dir "$staging" ./sdk/python
npm ci --prefix sdk/typescript --ignore-scripts --no-audit --no-fund
npm run build --prefix sdk/typescript
npm pack ./sdk/typescript --pack-destination "$staging" --ignore-scripts
for package in "$staging"/*.bundle "$staging"/*.whl "$staging"/*.tgz; do
    mv -- "$package" "$output/"
done
go version -m "$binary" > "$output/SBOM.txt"
{
    printf '\nRust SDK and guest agent dependencies\n'
    "${CARGO:-cargo}" tree --locked --workspace --manifest-path rust/Cargo.toml \
        --target x86_64-unknown-linux-gnu --edges normal
} >> "$output/SBOM.txt"
(
  cd "$output"
  sha256sum assistant-sandbox-linux-amd64 assistant-sandbox-core-linux-amd64.bundle \
      assistant_sandbox-*.whl assistant-sandbox-*.tgz SBOM.txt > SHA256SUMS
)
