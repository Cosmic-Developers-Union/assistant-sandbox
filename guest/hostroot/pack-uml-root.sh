#!/bin/sh
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

# Package the Debian tar and trusted guest startup helpers.
set -eu

debian=$1
work=$2
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
cd "$here/../.."

mkdir -p "$work/root"
fakeroot sh -ec '
    tar -xpf "$1" -C "$2"
    mke2fs -q -t ext4 -m 0 -d "$2" "$3" 3G
' sh "$debian" "$work/root" "$work/debian.ext4"
go run ./guest/hostroot/buildimage "$work/debian.ext4" "$work/uml-debian-amd64.qcow2.zst" "$work/uml-debian-amd64.index"
tar -xOf "$debian" ./usr/bin/busybox >"$work/busybox"
tar -xOf "$debian" ./usr/lib/x86_64-linux-gnu/ld-linux-x86-64.so.2 >"$work/loader"
tar -xOf "$debian" ./usr/lib/x86_64-linux-gnu/libc.so.6 >"$work/libc"
zstd -q -T1 -10 "$work/busybox" -o "$work/uml-bootstrap-amd64.zst"
zstd -q -T1 -10 "$work/loader" -o "$work/uml-loader-amd64.zst"
zstd -q -T1 -10 "$work/libc" -o "$work/uml-libc-amd64.zst"

mkdir -p "$work/state/upper" "$work/state/work" "$work/initroot/usr/lib/assistant-sandbox"
chmod 0700 "$work/state/work"
fakeroot sh -ec '
    chown -R 0:0 "$1"
    mke2fs -q -t ext4 -m 0 -L assistant-upper -d "$1" "$2" 8G
' sh "$work/state" "$work/system.ext4"
mke2fs -q -t ext4 -m 0 -L assistant-data "$work/data.ext4" 8G
for volume in system data; do
    go run ./guest/hostroot/buildimage "$work/$volume.ext4" "$work/uml-$volume-amd64.qcow2.zst"
done

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -buildvcs=false -trimpath -ldflags '-s -w' -o "$work/apt-relay" ./guest/hostroot/aptrelay
zstd -q -T1 -10 -o "$work/uml-apt-relay-amd64.zst" "$work/apt-relay"

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -buildvcs=false -trimpath -ldflags '-s -w' -o "$work/initroot/usr/lib/assistant-sandbox/assistant-init" ./guest/hostroot/init
tar --owner=0 --group=0 -cf "$work/sdk.tar" -C "$work/initroot" --no-recursion usr usr/lib usr/lib/assistant-sandbox usr/lib/assistant-sandbox/assistant-init
tar -Af "$work/sdk.tar" "$debian"
zstd -q -T2 -10 --check "$work/sdk.tar" -o "$work/rootfs-amd64.tar.zst"
sh "$here/split-rootfs.sh" "$work" "$here"
