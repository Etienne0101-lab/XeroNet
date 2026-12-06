#!/bin/sh
# NGP-FI installer common library — idempotency + --dry-run helpers.
# Sourced by install-{gateway,edge,mbn,controller}.sh. POSIX sh, no deps.
# Usage: . "$(dirname "$0")/lib/common.sh" ; ngpfi_parse_args "$@"
#
# --root <dir> sandboxes the installer: every absolute target path is
# prefixed with the root, so a real run under --root never touches the
# live system. Without --root the installer targets the live system and
# requires root (unless --dry-run).

NGPFI_DRY_RUN="${NGPFI_DRY_RUN:-0}"
NGPFI_ROOT="${NGPFI_ROOT:-}"
NGPFI_STATE_DIR="${NGPFI_STATE_DIR:-/var/lib/ngpfi}"
NGPFI_STATE_DIR_SET="${NGPFI_STATE_DIR_SET:-0}"
NGPFI_LOG="${NGPFI_LOG:-/var/log/ngpfi-install.log}"
NGPFI_CONFIG="${NGPFI_CONFIG:-}"
NGPFI_IMAGE="${NGPFI_IMAGE:-}"
NGPFI_IMAGE_SHA256="${NGPFI_IMAGE_SHA256:-}"
# Files actually written by this run (copy/write-if-changed only;
# dry-run never increments it). Installers log "$NGPFI_CHANGED
# changed" at the end so idempotency is visible in the log.
NGPFI_CHANGED=0

ngpfi_log()  { printf '[ngpfi] %s\n' "$*" ; }
ngpfi_warn() { printf '[ngpfi] WARN: %s\n' "$*" >&2 ; }
ngpfi_die()  { printf '[ngpfi] ERROR: %s\n' "$*" >&2 ; exit 1 ; }

# Parse installer args: --dry-run, --root, --state-dir, --config,
# --image, --image-sha256. Env vars of the same names are defaults.
ngpfi_parse_args() {
    while [ $# -gt 0 ]; do
        case "$1" in
            --dry-run) NGPFI_DRY_RUN=1 ;;
            --root) shift; NGPFI_ROOT="$1" ;;
            --root=*) NGPFI_ROOT="${1#--root=}" ;;
            --state-dir) shift; NGPFI_STATE_DIR="$1"; NGPFI_STATE_DIR_SET=1 ;;
            --state-dir=*) NGPFI_STATE_DIR="${1#--state-dir=}"; NGPFI_STATE_DIR_SET=1 ;;
            --config) shift; NGPFI_CONFIG="$1" ;;
            --config=*) NGPFI_CONFIG="${1#--config=}" ;;
            --image) shift; NGPFI_IMAGE="$1" ;;
            --image=*) NGPFI_IMAGE="${1#--image=}" ;;
            --image-sha256) shift; NGPFI_IMAGE_SHA256="$1" ;;
            --image-sha256=*) NGPFI_IMAGE_SHA256="${1#--image-sha256=}" ;;
            *) ngpfi_die "unknown argument: $1" ;;
        esac
        shift
    done
    if [ "$NGPFI_DRY_RUN" = "1" ]; then
        ngpfi_log "dry-run mode: no changes will be made"
    fi
    if [ -n "$NGPFI_ROOT" ]; then
        NGPFI_ROOT="${NGPFI_ROOT%/}"
        if [ "$NGPFI_STATE_DIR_SET" != "1" ]; then
            NGPFI_STATE_DIR="$NGPFI_ROOT/var/lib/ngpfi"
        fi
        ngpfi_log "sandbox root: $NGPFI_ROOT (nothing touches the live system)"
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

# Idempotent file write: only writes when bytes differ (cmp, not a
# stripped comparison — a trailing newline is content).
ngpfi_write_if_changed() {
    file="$1"; content="$2"
    tmp="$(mktemp)"
    printf '%s' "$content" > "$tmp"
    if [ -f "$file" ] && cmp -s "$tmp" "$file"; then
        rm -f "$tmp"
        return 0
    fi
    if [ "$NGPFI_DRY_RUN" = "1" ]; then
        printf '[dry-run] write %s (%s bytes)\n' "$file" "${#content}"
        rm -f "$tmp"
        return 0
    fi
    ngpfi_backup "$file"
    mkdir -p "$(dirname "$file")"
    cp "$tmp" "$file"
    rm -f "$tmp"
    NGPFI_CHANGED=$((NGPFI_CHANGED + 1))
}

# Idempotent file copy: only copies when bytes differ.
ngpfi_copy_if_changed() {
    src="$1"; dst="$2"
    if [ -f "$dst" ] && cmp -s "$src" "$dst"; then
        return 0
    fi
    if [ "$NGPFI_DRY_RUN" = "1" ]; then
        printf '[dry-run] copy %s -> %s\n' "$src" "$dst"
        return 0
    fi
    ngpfi_backup "$dst"
    mkdir -p "$(dirname "$dst")"
    cp -a "$src" "$dst"
    NGPFI_CHANGED=$((NGPFI_CHANGED + 1))
}

# Validate an OpenWrt UCI bundle: every non-empty, non-comment line must
# start with `config`, `option`, or `list`. Prints bad lines, exits 1.
ngpfi_validate_uci() {
    file="$1"
    awk '
        /^[[:space:]]*(#|$)/ { next }
        /^[[:space:]]*(config|option|list)[[:space:]]/ { next }
        { print "invalid UCI line in '"$file"': " $0; bad=1 }
        END { exit bad+0 }
    ' "$file"
}

# Idempotent `ip rule` add (live system only): no-op when the rule exists.
# Prints intent in dry-run. Returns 0 when skipped or applied.
ngpfi_ip_rule() {
    prio="$1"; fwmark="$2"; table="$3"
    if [ "$NGPFI_DRY_RUN" = "1" ]; then
        printf '[dry-run] ip rule add prio %s fwmark %s table %s\n' "$prio" "$fwmark" "$table"
        return 0
    fi
    if ! command -v ip >/dev/null 2>&1; then
        ngpfi_warn "ip not found — policy rule prio $prio fwmark $fwmark table $table not applied"
        return 0
    fi
    if ip rule show | grep -q "fwmark $fwmark.*lookup $table"; then
        return 0
    fi
    ip rule add prio "$prio" fwmark "$fwmark" table "$table"
}

# Validate an nftables ruleset. Tries `nft -c -f` first; when netlink is
# unavailable (sandbox/VM without NET_ADMIN) it falls back to a structural
# check (balanced braces, required table/chains/default-deny, and a
# token allowlist per line) and says so plainly. A real syntax error
# still fails the install on a host where nft can run; the structural
# check catches unknown tokens and unbalanced braces anywhere.
ngpfi_validate_nft() {
    file="$1"
    if [ "$NGPFI_DRY_RUN" = "1" ]; then
        printf '[dry-run] nft -c -f %s\n' "$file"
        return 0
    fi
    if ! command -v nft >/dev/null 2>&1; then
        ngpfi_warn "nft not found — ruleset installed but not validated on this host"
        return 0
    fi
    err="$(mktemp)"
    if nft -c -f "$file" 2>"$err"; then
        rm -f "$err"
        ngpfi_log "nftables ruleset validates: $file"
        return 0
    fi
    if grep -q "Operation not permitted\|Unable to initialize Netlink" "$err"; then
        rm -f "$err"
        ngpfi_log "nft netlink unavailable in this environment — structural check only: $file"
        ngpfi_validate_nft_structural "$file" || ngpfi_die "nftables ruleset failed structural validation: $file"
        ngpfi_log "nftables ruleset passes structural check: $file"
        return 0
    fi
    cat "$err" >&2
    rm -f "$err"
    ngpfi_die "nftables ruleset failed validation: $file"
}

# Structural nftables check: balanced braces, `table inet ngpfi`,
# at least one chain and one default-deny policy, and every statement
# line starts with a known nftables token (rendered rulesets are
# one rule per line, so this is exact for our files).
ngpfi_validate_nft_structural() {
    file="$1"
    awk '
        /^[[:space:]]*(#|$)/ { next }
        {
            line=$0
            sub(/^[[:space:]]+/, "", line)
            if (line ~ /^(table|chain|type|policy|iif|iifname|oif|oifname|ct|log|ip|meta|tcp|udp|accept|drop|reject|masquerade|snat|dnat|jump|goto|return|counter|limit|comment|set|include|define|flush|\}|\{)/) {
                for (i=1; i<=length($0); i++) { c=substr($0,i,1); if (c=="{") n++; if (c=="}") n-- }
                if ($0 ~ /table inet ngpfi/) table=1
                if ($0 ~ /chain (input|forward|postrouting)/) chain++
                if ($0 ~ /policy drop/) drop++
                next
            }
            print "unknown nftables statement: " $0; bad=1
        }
        END {
            if (n != 0) { print "unbalanced braces"; bad=1 }
            if (!table) { print "missing table inet ngpfi"; bad=1 }
            if (chain < 1) { print "missing chains"; bad=1 }
            if (drop < 1) { print "missing default-deny policy"; bad=1 }
            exit bad+0
        }
    ' "$file"
}
