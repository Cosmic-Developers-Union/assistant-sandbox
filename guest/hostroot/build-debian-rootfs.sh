#!/bin/sh
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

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
packages=bash,build-essential,busybox-static,ca-certificates,curl,file,git,iproute2,jq,less
packages="$packages,nodejs,npm,openssh-client,pkgconf,procps,python3,python3-dev,python3-pip,python3-venv"
packages="$packages,tcc,tree,unzip,xz-utils,zip,zstd"
packages="$packages,dbus-x11,firefox-esr,fonts-dejavu,imagemagick,mousepad,openbox,xauth,xdotool,xterm,tigervnc-standalone-server"
mmdebstrap --mode=fakechroot --variant=minbase --architectures="$arch" --components=main \
    --dpkgopt='force-unsafe-io' \
    --include="$packages" \
    '--customize-hook=rm -f "$1/etc/hostname" "$1/etc/resolv.conf"' \
    trixie "$2" http://deb.debian.org/debian
