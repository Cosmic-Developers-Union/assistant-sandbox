# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

# Read debug-priority initcall records after the guest command has finished.
bb dmesg -s 1048576 | bb awk '
{
    stamp = $0
    sub(/^\[[[:space:]]*/, "", stamp)
    sub(/\].*/, "", stamp)
    sub(/^\[[^]]+\][[:space:]]*/, "")
}
/^(smp: Brought up|Trying to unpack rootfs|Freeing initrd memory|Freeing unused kernel image|Run \/init as init process)/ {
    printf "kernel milestone guest +%.3fs %s\n", stamp + 0, $0
}
$1 == "initcall" && $3 == "returned" && $5 == "after" && $7 == "usecs" {
    elapsed = $6 + 0
    count++
    total += elapsed
    for (i = 1; i <= 12; i++) {
        if (i > kept || elapsed > durations[i]) {
            if (kept < 12) kept++
            for (j = kept; j > i; j--) {
                durations[j] = durations[j-1]
                entries[j] = entries[j-1]
            }
            durations[i] = elapsed
            entries[i] = sprintf("%7.2f ms %s (guest end +%.3fs, rc=%s)", elapsed / 1000, $2, stamp + 0, $4)
            break
        }
    }
}
END {
    if (count == 0) {
        print "initcall records unavailable"
    } else {
        printf "initcalls captured %d, sum %.1f ms, slowest %d\n", count, total / 1000, kept
        for (i = 1; i <= kept; i++) print "initcall " entries[i]
    }
}' | while IFS= read -r record; do
    printf '<3>assistant-boot-profile: %s\n' "$record" 2>/dev/null >/dev/kmsg || :
done
