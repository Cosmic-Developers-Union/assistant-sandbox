#!/bin/sh
set -eu

if [ "$#" -ne 2 ]; then
    echo "usage: $0 amd64|arm64 OUTPUT.tar" >&2
    exit 2
fi
case "$1" in
    amd64|arm64) arch=$1 ;;
    *) echo "unsupported rootfs architecture: $1" >&2; exit 2 ;;
esac

export SOURCE_DATE_EPOCH="${SOURCE_DATE_EPOCH:-1764547200}"
mmdebstrap --variant=minbase --architectures="$arch" --components=main \
    --dpkgopt='force-unsafe-io' \
    --include=bash,busybox-static,ca-certificates,git,iproute2,libc6-dev,nodejs,npm,procps,python3,tcc \
    '--customize-hook=rm -f "$1/etc/hostname" "$1/etc/resolv.conf"' \
    trixie "$2" http://deb.debian.org/debian
