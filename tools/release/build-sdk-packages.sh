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
        cargo_build=zigbuild
        cargo_target=$target.2.28
        wheel_args="--locked --zig --compatibility manylinux_2_28 --target $target"
        addon=libassistant_sandbox_node.so
        platform=linux-x64
        repository=$(pwd)
        ;;
    MINGW*|MSYS*|CYGWIN*)
        target=x86_64-pc-windows-msvc
        cargo_build=build
        cargo_target=$target
        wheel_args=--locked
        addon=assistant_sandbox_node.dll
        platform=win32-x64
        repository=$(pwd -W)
        ;;
    *) echo "Native SDK packages require Linux or Windows amd64" >&2; exit 1 ;;
esac

CARGO_TARGET_DIR="$repository/rust/target"
export CARGO_TARGET_DIR
sdk_version=$("${CARGO:-cargo}" metadata --locked --no-deps --format-version 1 --manifest-path rust/Cargo.toml |
    "$python" -c 'import json, sys; print(next(p["version"] for p in json.load(sys.stdin)["packages"] if p["name"] == "assistant-sandbox-python"))')
npm_version=$(node -p 'require("./sdk/typescript/package.json").version')
if [ "$npm_version" != "$sdk_version" ]; then
    echo "Rust and npm SDK versions differ (${sdk_version}, ${npm_version})" >&2
    exit 1
fi

cmp LICENSE sdk/python/LICENSE
stage=$(mktemp -d "$output/.sdk.XXXXXX")
trap 'rm -rf "$stage"' EXIT
MATURIN_PEP517_ARGS="$wheel_args" "$python" -m pip wheel --no-deps --wheel-dir "$stage" ./sdk/python
"${CARGO:-cargo}" "$cargo_build" --release --locked --manifest-path rust/Cargo.toml --target "$cargo_target" -p assistant-sandbox-node
npm ci --prefix sdk/typescript --ignore-scripts --no-audit --no-fund
rm -rf sdk/typescript/dist
npm run build --prefix sdk/typescript
cp LICENSE sdk/typescript/dist/LICENSE
mkdir -p sdk/typescript/dist/native
cp "rust/target/$target/release/$addon" "sdk/typescript/dist/native/$platform.node"
# Include the native target in the tarball name since npm uses only name/version.
npm pack ./sdk/typescript --pack-destination "$stage" --ignore-scripts
for package in "$stage"/*.tgz; do
    name=$(basename "$package" .tgz)
    mv -- "$package" "$output/$name-$platform.tgz"
done
mv -- "$stage"/*.whl "$output/"
