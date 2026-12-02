#!/bin/sh
# Regenerate the bundled UML kernel from the pinned Debian source package.
set -eu
export LC_ALL=C

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/assistant-uml-build.XXXXXX")
trap 'rm -rf "$work"' EXIT
source_url=https://deb.debian.org/debian/pool/main/l/linux/linux-source-6.12_6.12.117-1_all.deb
source_deb=${1:-"$work/linux-source.deb"}
if [ "$#" -eq 0 ]; then
    curl -fsSL "$source_url" -o "$source_deb"
fi
printf '%s  %s\n' 9141325315c7f1eca682113d185a8c77c82814aa6e32f7e127e61d6106403835 "$source_deb" | sha256sum -c -
dpkg-deb -x "$source_deb" "$work/package"
mkdir "$work/source" "$work/build"
tar -xJf "$work/package/usr/src/linux-source-6.12.tar.xz" -C "$work/source" --strip-components=1
patch -d "$work/source" -p1 < "$here/uml-ubd-fd.patch"
patch -d "$work/source" -p1 < "$here/uml-channel.patch"
patch -d "$work/source" -p1 < "$here/uml-block-batch.patch"

kernel_make() {
    make -C "$work/source" ARCH=um SUBARCH=x86_64 O="$work/build" "$@"
}
kernel_make defconfig
"$work/source/scripts/config" --file "$work/build/.config" \
    --disable HOSTFS --disable UML_NET --disable MCONSOLE --disable MODULES \
    --disable VIRTIO_UML --disable UML_WATCHDOG --disable STATIC_LINK \
    --disable RAID6_PQ_BENCHMARK \
    --disable DEBUG_INFO_DWARF_TOOLCHAIN_DEFAULT --enable DEBUG_INFO_NONE \
    --enable BLK_DEV_UBD --enable EXT4_FS --enable BTRFS_FS --enable OVERLAY_FS --enable TMPFS --enable UML_RANDOM \
    --enable NET_9P --enable NET_9P_FD --enable 9P_FS \
    --enable UNIX98_PTYS --enable IKCONFIG --enable BLK_DEV_INITRD --enable RD_GZIP
kernel_make olddefconfig
kernel_make -j"${JOBS:-4}" linux
strip --strip-all -o "$work/linux" "$work/build/linux"
zstd -q -T1 -10 "$work/linux" -o "$work/uml-kernel-amd64.zst"
mv "$work/uml-kernel-amd64.zst" "$here/uml-kernel-amd64.zst"
