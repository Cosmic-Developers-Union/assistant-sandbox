(
    bb sleep 8
    printf 'TRACE watchdog running\n' >&5
    for task in /proc/[0-9]*; do
        name=
        read -r name <"$task/comm" 2>/dev/null || :
        case "$name" in
            sh|dash|bash|uname)
                wait=
                syscall=
                read -r wait <"$task/wchan" 2>/dev/null || :
                read -r syscall rest <"$task/syscall" 2>/dev/null || :
                printf 'TRACE %s %.14s\n' "${task##*/}" "$name" >&5
                printf 'TRACE wait %.19s\n' "$wait" >&5
                printf 'TRACE syscall %.16s\n' "$syscall" >&5
                ;;
        esac
    done
) &
