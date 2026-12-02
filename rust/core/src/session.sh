#!/bin/busybox sh
set -e
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin
export HOME=/root LANG=C.UTF-8 LC_ALL=C.UTF-8 USER=root LOGNAME=root TMPDIR=/tmp
export XDG_CONFIG_HOME=/root/.config XDG_DATA_HOME=/root/.local/share
export XDG_STATE_HOME=/root/.local/state XDG_CACHE_HOME=/root/.cache XDG_RUNTIME_DIR=/run/user/0
export HISTFILE=/root/.local/state/bash/history ASSISTANT_SANDBOX_BACKEND=linux/amd64
export PS1='sandbox:${PWD}\$ '
bb() { /run/assistant-sandbox/busybox "$@"; }
bb mount -t proc proc /proc
bb mount -t sysfs sysfs /sys
printf '2048\n' >/sys/block/ubda/queue/read_ahead_kb
bb mkdir -p /dev/pts /dev/shm
bb mount -t devpts devpts /dev/pts
bb mount -t tmpfs tmpfs /dev/shm
printf '125\n' >/proc/exitcode
bb hostname sandbox
bb stty -F /dev/tty3 -opost -echo
bb mkdir -p /root/workspace /run/user
bb mkdir -m 0700 /run/user/0
