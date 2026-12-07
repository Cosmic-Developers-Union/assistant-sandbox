#!/bin/sh
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

set -eu

if [ "$#" -ne 2 ]; then
    echo "usage: $0 REPOSITORY_DIRECTORY SIGNING_KEY_FINGERPRINT" >&2
    exit 2
fi

cd "$1"
test -d pool
key=$2
suite=trixie
release="dists/$suite"
packages="$release/main/binary-amd64"
mkdir -p "$packages"
stage=$(mktemp -d .apt-index.XXXXXX)
trap 'rm -rf "$stage"' EXIT

# Keep existing package files in pool/ to support older clients and rollbacks.
apt-ftparchive packages pool >"$stage/Packages"
test -s "$stage/Packages"
gzip -n -c "$stage/Packages" >"$stage/Packages.gz"
mv "$stage/Packages" "$stage/Packages.gz" "$packages/"
for name in Packages Packages.gz; do
    for algorithm in 256 512; do
        digest=$(sha"${algorithm}"sum <"$packages/$name")
        digest=${digest%% *}
        mkdir -p "$packages/by-hash/SHA$algorithm"
        cp "$packages/$name" "$packages/by-hash/SHA$algorithm/$digest"
    done
done

apt-ftparchive \
    -o APT::FTPArchive::Release::Origin=AssistantSandbox \
    -o APT::FTPArchive::Release::Label=AssistantSandbox \
    -o APT::FTPArchive::Release::Suite="$suite" \
    -o APT::FTPArchive::Release::Codename="$suite" \
    -o APT::FTPArchive::Release::Architectures=amd64 \
    -o APT::FTPArchive::Release::Components=main \
    -o APT::FTPArchive::Release::Acquire-By-Hash=yes \
    release "$release" >"$stage/Release"
gpg --batch --yes --local-user "$key" --clearsign --output "$stage/InRelease" "$stage/Release"
gpg --batch --export "$key" >"$stage/assistant-sandbox-archive.gpg"
test -s "$stage/assistant-sandbox-archive.gpg"
mv "$stage/assistant-sandbox-archive.gpg" .
mv "$stage/Release" "$stage/InRelease" "$release/"
