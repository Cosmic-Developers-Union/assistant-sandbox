#!/bin/sh
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

set -eu

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
cd "$here/../.."
id=$(sha256sum go.mod go.sum "$here"/assets.Dockerfile "$here"/build-*.sh \
    "$here"/pack-uml-root.sh "$here"/split-rootfs.sh "$here"/*.patch \
    "$here"/aptrelay/*.go "$here"/buildimage/*.go "$here"/init/*.go \
    filesystem/qcowfs/*.go internal/third_party/qcow2lib/*.go |
    awk '{print $1}' | sha256sum | cut -d' ' -f1)

if [ "${1:-}" = --print-id ]; then
    printf '%s\n' "$id"
    exit 0
fi

exec 9>"$here/.assets-lock"
flock 9
if [ "$(cat "$here/.assets-id" 2>/dev/null || true)" = "$id" ] && \
   [ -s "$here/uml-kernel-amd64.zst" ] && [ -s "$here/qemu-kernel-amd64.zst" ] && [ -s "$here/uml-debian-amd64.index" ] && \
   [ -s "$here/uml-debian-amd64.qcow2.zst.part00" ] && [ -s "$here/rootfs-amd64.tar.zst.part00" ] && \
   [ -s "$here/archive_digest.go" ]; then
    exit 0
fi

rm -f "$here/.assets-id"
docker build --platform linux/amd64 --network host -f "$here/assets.Dockerfile" -t assistant-sandbox-guest-builder "$here"
docker run --rm --platform linux/amd64 --network host -v "$PWD:/src" -v "$(go env GOROOT):/opt/go:ro" \
    -e "JOBS=${JOBS:-4}" -e "ASSET_UID=$(id -u)" -e "ASSET_GID=$(id -g)" \
    assistant-sandbox-guest-builder sh -ec '
        export PATH=/opt/go/bin:$PATH
        sh guest/hostroot/build-uml.sh
        sh guest/hostroot/build-qemu-kernel.sh
        sh guest/hostroot/build-uml-root.sh
        chown "$ASSET_UID:$ASSET_GID" guest/hostroot/*.zst guest/hostroot/*.zst.part* \
            guest/hostroot/uml-debian-amd64.index guest/hostroot/archive_digest.go
    '
printf '%s\n' "$id" >"$here/.assets-id"
