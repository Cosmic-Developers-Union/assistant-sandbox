#!/bin/sh
set -eu

if [ "$#" -ne 2 ]; then
  echo "usage: $0 OUTPUT_DIRECTORY VERSION" >&2
  exit 2
fi

output=$1
version=$2
mkdir -p "$output"
binary="$output/assistant-sandbox-linux-amd64"
make build GOOS=linux GOARCH=amd64 VERSION="$version" CLI_OUTPUT="$binary"
go version -m "$binary" > "$output/SBOM.txt"
(
  cd "$output"
  sha256sum assistant-sandbox-linux-amd64 SBOM.txt > SHA256SUMS
)
