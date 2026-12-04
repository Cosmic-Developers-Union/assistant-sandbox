# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

printf '2048\n' >/sys/block/ubda/queue/read_ahead_kb
printf '125\n' >/proc/exitcode
bb stty -F /dev/tty3 -opost -echo
control=/dev/tty3 output=/dev/tty1 diagnostic=/dev/tty2
