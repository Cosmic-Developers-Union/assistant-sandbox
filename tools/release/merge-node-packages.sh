#!/bin/sh
set -eu

directory=$1
version=$2
linux="$directory/assistant-sandbox-$version-linux-x64.tgz"
windows="$directory/assistant-sandbox-$version-win32-x64.tgz"
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT

tar -xzf "$linux" -C "$stage"
tar -xOzf "$windows" package/package.json > "$stage/windows.json"
node --input-type=commonjs - "$stage" "$version" <<'JS'
const { join } = require("node:path");
const [, , stage, version] = process.argv;
for (const file of ["package/package.json", "windows.json"]) {
  const config = require(join(stage, file));
  if (config.name !== "assistant-sandbox" || config.version !== version) {
    throw new Error(`Unexpected npm package identity in ${file}`);
  }
}
JS
tar -xzf "$windows" -C "$stage" package/dist/native/win32-x64.node
test -s "$stage/package/dist/native/linux-x64.node"
test -s "$stage/package/dist/native/win32-x64.node"
npm pack "$stage/package" --pack-destination "$directory" --ignore-scripts
rm -- "$linux" "$windows"
