#!/bin/sh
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
  SBOM.txt \
  SHA256SUMS; do
  test -s "$asset"
  if [ "$asset" != SHA256SUMS ]; then
    grep -F " $asset" SHA256SUMS >/dev/null
  fi
done

sha256sum -c SHA256SUMS
grep -q 'assistant-sandbox' SBOM.txt

file assistant-sandbox-linux-amd64 | grep -F 'ELF 64-bit LSB executable, x86-64'

chmod a+x assistant-sandbox-linux-amd64
actual=$(PATH=/nonexistent ./assistant-sandbox-linux-amd64 --version)
test "$actual" = "assistant-sandbox $version"
echo "release download verification passed: $version"
