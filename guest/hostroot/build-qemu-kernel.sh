#!/bin/sh
# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

# Build the Linux amd64 guest kernel used by the QEMU TCG backend.
set -eu
export LC_ALL=C

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/assistant-qemu-kernel.XXXXXX")
trap 'rm -rf "$work"' EXIT
source_deb=${1:-"$work/linux-source.deb"}
if [ "$#" -eq 0 ]; then
    curl -fsSL --retry 3 https://snapshot.debian.org/file/ddb56462304b35962000df021cd2cd9619ad1793 -o "$source_deb"
fi
printf '%s  %s\n' 9141325315c7f1eca682113d185a8c77c82814aa6e32f7e127e61d6106403835 "$source_deb" | sha256sum -c -
dpkg-deb -x "$source_deb" "$work/package"
mkdir "$work/source" "$work/build"
tar -xJf "$work/package/usr/src/linux-source-6.12.tar.xz" -C "$work/source" --strip-components=1

kernel_make() {
    make -C "$work/source" ARCH=x86 O="$work/build" "$@"
}
kernel_make x86_64_defconfig
"$work/source/scripts/config" --file "$work/build/.config" \
    --disable MODULES --disable DEBUG_INFO --enable DEBUG_INFO_NONE \
    --disable DRM --disable SOUND --disable USB_SUPPORT --disable WLAN \
    --disable MEDIA_SUPPORT --disable HID_SUPPORT --disable ATA \
    --disable SCSI --disable NVME_CORE --disable RAID6_PQ_BENCHMARK \
    --enable DEVTMPFS --enable DEVTMPFS_MOUNT --enable BLK_DEV_INITRD \
    --enable PCI --enable VIRTIO_MENU --enable VIRTIO_PCI \
    --enable VIRTIO_BLK --enable VIRTIO_CONSOLE \
    --enable EXT4_FS --enable BTRFS_FS --enable OVERLAY_FS \
    --enable TMPFS --enable TMPFS_POSIX_ACL --enable UNIX98_PTYS \
    --enable NET_9P --enable NET_9P_FD --enable NET_9P_VIRTIO --enable 9P_FS
build_kernel() {
    kernel_make olddefconfig
    kernel_make -j"${JOBS:-4}" bzImage
    zstd -q -T1 -10 "$work/build/arch/x86/boot/bzImage" -o "$1"
}

if [ -n "${ASB_QEMU_COMPRESSION_PAIR:-}" ]; then
    mkdir -p "$ASB_QEMU_COMPRESSION_PAIR"
    export KBUILD_BUILD_VERSION=1 KBUILD_BUILD_TIMESTAMP='2026-01-01 00:00:00 UTC'
    config=$work/source/scripts/config
    "$config" --file "$work/build/.config" --enable KERNEL_GZIP --disable KERNEL_LZ4
    build_kernel "$ASB_QEMU_COMPRESSION_PAIR/gzip.bzImage.zst"
    cp "$work/build/.config" "$ASB_QEMU_COMPRESSION_PAIR/gzip.config"
    "$config" --file "$work/build/.config" --disable KERNEL_GZIP --enable KERNEL_LZ4
    build_kernel "$ASB_QEMU_COMPRESSION_PAIR/lz4.bzImage.zst"
    cp "$work/build/.config" "$ASB_QEMU_COMPRESSION_PAIR/lz4.config"
else
    build_kernel "$work/qemu-kernel-amd64.zst"
    mv "$work/qemu-kernel-amd64.zst" "$here/qemu-kernel-amd64.zst"
fi
