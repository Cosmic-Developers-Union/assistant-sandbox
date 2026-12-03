#!/bin/sh
set -eu

output=$1
python=$2
mkdir -p "$output"
output=$(cd "$output" && pwd)
case "$(uname -m)" in
    x86_64|amd64) ;;
    *) echo "Native SDK packages require an amd64 host" >&2; exit 1 ;;
esac

case "$(uname -s)" in
    Linux)
        target=x86_64-unknown-linux-gnu
        addon=libassistant_sandbox_node.so
        platform=linux-x64
        repository=$(pwd)
        ;;
    MINGW*|MSYS*|CYGWIN*)
        target=x86_64-pc-windows-msvc
        addon=assistant_sandbox_node.dll
        platform=win32-x64
        repository=$(pwd -W)
        ;;
    *) echo "Native SDK packages require Linux or Windows amd64" >&2; exit 1 ;;
esac

CARGO_TARGET_DIR="$repository/rust/target"
export CARGO_TARGET_DIR
MATURIN_PEP517_ARGS=--locked "$python" -m pip wheel --no-deps --wheel-dir "$output" ./sdk/python
"${CARGO:-cargo}" build --release --locked --manifest-path rust/Cargo.toml --target "$target" -p assistant-sandbox-node
npm ci --prefix sdk/typescript --ignore-scripts --no-audit --no-fund
npm run build --prefix sdk/typescript
cp "rust/target/$target/release/$addon" sdk/typescript/dist/assistant_sandbox.node
# Include the native target in the tarball name since npm uses only name/version.
stage=$(mktemp -d "$output/.npm.XXXXXX")
trap 'rm -rf "$stage"' EXIT
npm pack ./sdk/typescript --pack-destination "$stage" --ignore-scripts
for package in "$stage"/*.tgz; do
    name=$(basename "$package" .tgz)
    mv -- "$package" "$output/$name-$platform.tgz"
done
