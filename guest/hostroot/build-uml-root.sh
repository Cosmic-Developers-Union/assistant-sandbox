#!/bin/sh
# Regenerate the application assets. Building the CLI uses the bundled files.
set -eu

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
cd "$here/../.."
debian=${1:?supply the pinned Debian trixie amd64 rootfs archive}
printf '%s  %s\n' 40748add9f4f6f944f334cbfc286590d6e93f60fb06f6ee7ffa1b894080ad861 "$debian" | sha256sum -c -
work=$(mktemp -d "${TMPDIR:-/tmp}/assistant-uml-root.XXXXXX")
trap 'rm -rf "$work"' EXIT

zstd -dc "$here/rootfs-amd64.tar.zst" >"$work/alpine.tar"
gzip -dc "$debian" >"$work/debian.tar"
for core in alpine debian; do
    capacity=1G
    if [ "$core" = debian ]; then
        capacity=8G
    fi
    mke2fs -q -t ext4 -m 0 -d "$work/$core.tar" "$work/$core.ext4" "$capacity"
    go run ./guest/hostroot/buildimage "$work/$core.ext4" "$work/uml-$core-amd64.qcow2.zst"
    mv "$work/uml-$core-amd64.qcow2.zst" "$here/uml-$core-amd64.qcow2.zst"
done
mkdir -p "$work/state/upper" "$work/state/work"
chmod 0700 "$work/state/work"
tar -cf "$work/state.tar" --owner=0 --group=0 -C "$work/state" upper work
mke2fs -q -t ext4 -m 0 -L assistant-upper -d "$work/state.tar" "$work/system.ext4" 8G
mke2fs -q -t ext4 -m 0 -L assistant-data "$work/data.ext4" 8G
for volume in system data; do
    go run ./guest/hostroot/buildimage "$work/$volume.ext4" "$work/uml-$volume-amd64.qcow2.zst"
    mv "$work/uml-$volume-amd64.qcow2.zst" "$here/"
done
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags '-s -w' -o "$work/apt-relay" ./guest/hostroot/aptrelay
zstd -q -T1 -10 -o "$work/uml-apt-relay-amd64.zst" "$work/apt-relay"
mv "$work/uml-apt-relay-amd64.zst" "$here/uml-apt-relay-amd64.zst"
tar -xOf "$work/debian.tar" usr/lib/x86_64-linux-gnu/ld-linux-x86-64.so.2 | zstd -q -T1 -10 -o "$work/uml-loader-amd64.zst"
tar -xOf "$work/debian.tar" usr/lib/x86_64-linux-gnu/libc.so.6 | zstd -q -T1 -10 -o "$work/uml-libc-amd64.zst"
mv "$work/uml-loader-amd64.zst" "$work/uml-libc-amd64.zst" "$here/"
