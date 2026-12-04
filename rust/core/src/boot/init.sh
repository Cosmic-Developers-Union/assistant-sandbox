# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0


if [ -f /assistant-import.tar ]; then
    /bin/busybox tar -x -f /assistant-import.tar -C /root
    /bin/busybox sync -f /root
fi
/bin/busybox mkdir -p /root/dev /root/run /root/proc /root/sys /root/tmp
/bin/busybox mount -t devtmpfs devtmpfs /root/dev
/bin/busybox mount -t tmpfs tmpfs /root/run
/bin/busybox mkdir -m 0700 /root/run/assistant-sandbox
/bin/busybox cp /assistant-session /root/run/assistant-sandbox/session
/bin/busybox cp /bin/busybox /root/run/assistant-sandbox/busybox
/bin/busybox cp /assistant-agent /root/run/assistant-sandbox/agent
/bin/busybox mkdir -p /root/run/terminfo/x
/bin/busybox cp /xterm-ghostty /root/run/terminfo/x/xterm-ghostty
export TERMINFO_DIRS=/run/terminfo:
exec /bin/busybox switch_root /root /bin/sh /run/assistant-sandbox/session
