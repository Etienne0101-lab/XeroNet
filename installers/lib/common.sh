#!/bin/sh
# NGP-FI installer common library — idempotency + --dry-run helpers.
# Sourced by install-{gateway,edge,mbn,controller}.sh. POSIX sh, no deps.
# Usage: . "$(dirname "$0")/lib/common.sh" ; ngpfi_parse_args "$@"

NGPFI_DRY_RUN="${NGPFI_DRY_RUN:-0}"
NGPFI_STATE_DIR="${NGPFI_STATE_DIR:-/var/lib/ngpfi}"
NGPFI_LOG="${NGPFI_LOG:-/var/log/ngpfi-install.log}"

ngpfi_log()  { printf '[ngpfi] %s\n' "$*" ; }
ngpfi_warn() { printf '[ngpfi] WARN: %s\n' "$*" >&2 ; }
ngpfi_die()  { printf '[ngpfi] ERROR: %s\n' "$*" >&2 ; exit 1 ; }

# Parse --dry-run (and --state-dir) out of the installer's args.
ngpfi_parse_args() {
    while [ $# -gt 0 ]; do
        case "$1" in
            --dry-run) NGPFI_DRY_RUN=1 ;;
            --state-dir) shift; NGPFI_STATE_DIR="$1" ;;
            --state-dir=*) NGPFI_STATE_DIR="${1#--state-dir=}" ;;
            *) ngpfi_die "unknown argument: $1" ;;
        esac
        shift
    done
    if [ "$NGPFI_DRY_RUN" = "1" ]; then
        ngpfi_log "dry-run mode: no changes will be made"
    fi
}

# Run a command, or print it in dry-run mode. Returns the command's status.
ngpfi_run() {
    if [ "$NGPFI_DRY_RUN" = "1" ]; then
        printf '[dry-run] %s\n' "$*"
        return 0
    fi
    "$@"
}

ngpfi_require_root() {
    if [ "$(id -u)" -ne 0 ]; then
        ngpfi_die "this installer must run as root (use sudo)"
    fi
}

ngpfi_detect_arch() {
    uname -m
}

ngpfi_detect_os() {
    if [ -f /etc/os-release ]; then
        # shellcheck disable=SC1091
        . /etc/os-release
        printf '%s %s' "${ID:-unknown}" "${VERSION_ID:-}"
    else
        printf 'unknown'
    fi
}

# Idempotent directory creation (records intent in dry-run).
ngpfi_ensure_dir() {
    dir="$1"; mode="${2:-0755}"
    if [ -d "$dir" ]; then
        return 0
    fi
    ngpfi_run mkdir -p "$dir"
    ngpfi_run chmod "$mode" "$dir"
}

# Idempotent line-in-file: appends the line only if not already present.
ngpfi_ensure_line() {
    file="$1"; line="$2"
    if [ -f "$file" ] && grep -Fxq -- "$line" "$file"; then
        return 0
    fi
    if [ "$NGPFI_DRY_RUN" = "1" ]; then
        printf '[dry-run] append to %s: %s\n' "$file" "$line"
        return 0
    fi
    printf '%s\n' "$line" >> "$file"
}

# Back up a file before overwriting (no-op if the file does not exist or a
# backup already exists for this run).
ngpfi_backup() {
    file="$1"
    [ -f "$file" ] || return 0
    backup="${file}.ngpfi-bak"
    if [ -f "$backup" ]; then
        return 0
    fi
    ngpfi_run cp -a "$file" "$backup"
}

# Idempotent file write: only writes when content differs.
ngpfi_write_if_changed() {
    file="$1"; content="$2"
    if [ -f "$file" ] && [ "$(cat "$file")" = "$content" ]; then
        return 0
    fi
    if [ "$NGPFI_DRY_RUN" = "1" ]; then
        printf '[dry-run] write %s (%s bytes)\n' "$file" "${#content}"
        return 0
    fi
    ngpfi_backup "$file"
    printf '%s' "$content" > "$file"
}
