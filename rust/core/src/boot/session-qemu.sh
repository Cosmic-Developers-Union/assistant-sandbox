# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

for entry in /sys/class/virtio-ports/*; do
    [ -f "$entry/name" ] || continue
    name=$(bb cat "$entry/name")
    bb ln -s "${entry##*/}" "/dev/$name"
done
control=/dev/assistant-control output=/dev/assistant-output diagnostic=/dev/assistant-error
