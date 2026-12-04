# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

# This mount survives switch_root and supplies defaults below the writable layer.
/bin/busybox mount -t tmpfs -o size=64k,mode=0755,nodev,nosuid,noexec defaults /defaults
/bin/busybox mkdir -m 0700 /defaults/root
/bin/busybox cat /lower/root/.bashrc /assistant-prompt >/defaults/root/.bashrc
/bin/busybox mount -t tmpfs -o remount,ro,nodev,nosuid,noexec defaults /defaults
