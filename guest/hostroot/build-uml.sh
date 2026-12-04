#!/bin/sh
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

# Regenerate the bundled UML kernel from a pinned Linux LTS release.
set -eu
export LC_ALL=C

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/assistant-uml-build.XXXXXX")
trap 'rm -rf "$work"' EXIT
source_url=https://cdn.kernel.org/pub/linux/kernel/v6.x/linux-6.18.66.tar.xz
source_tar=${1:-"$work/linux-source.tar.xz"}
if [ "$#" -eq 0 ]; then
    curl -fsSL --retry 3 "$source_url" -o "$source_tar"
fi
printf '%s  %s\n' ec20b4abccab56c0656ae93aa869d650b3436edb6a88cf557b66fb44911811a9 "$source_tar" | sha256sum -c -
mkdir "$work/source" "$work/build"
tar -xJf "$source_tar" -C "$work/source" --strip-components=1
patch -d "$work/source" -p1 < "$here/uml-ubd-fd.patch"
patch -d "$work/source" -p1 < "$here/uml-channel.patch"
patch -d "$work/source" -p1 < "$here/uml-block-batch.patch"
patch -d "$work/source" -p1 < "$here/uml-executable-stub.patch"

kernel_make() {
    make -C "$work/source" ARCH=um SUBARCH=x86_64 O="$work/build" "$@"
}
kernel_make defconfig
"$work/source/scripts/config" --file "$work/build/.config" \
    --disable HOSTFS --disable UML_NET_VECTOR --disable MCONSOLE --disable MODULES \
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
