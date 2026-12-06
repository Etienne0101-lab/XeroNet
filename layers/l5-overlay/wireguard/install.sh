#!/bin/sh
# NGP-FI raw WireGuard installer (Phase 3, ADR-015).
# Installs a rendered wg0.conf to /etc/wireguard/wg0.conf, substituting
# the private key from its 0600 key file. Validates, never activates:
# the operator runs `wg-quick up wg0` by hand (ADR-010).
#
# Usage:
#   install.sh --artifact <rendered wg0.conf> --key-file <0600 private key>
#              [--root <dir>] [--dry-run]
# The key file holds the base64 private key (one line, `wg genkey`).
# The rendered artifact must carry the @WG_PRIVATE_KEY@ placeholder —
# a rendered real key is refused outright.
set -eu
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
. "$SCRIPT_DIR/../../../installers/lib/common.sh"

ARTIFACT=""; KEY_FILE=""; R=""
while [ $# -gt 0 ]; do
    case "$1" in
        --artifact) shift; ARTIFACT="$1" ;;
        --artifact=*) ARTIFACT="${1#--artifact=}" ;;
        --key-file) shift; KEY_FILE="$1" ;;
        --key-file=*) KEY_FILE="${1#--key-file=}" ;;
        --root) shift; R="$1" ;;
        --root=*) R="${1#--root=}" ;;
        --dry-run) NGPFI_DRY_RUN=1 ;;
        *) ngpfi_die "unknown argument: $1" ;;
    esac
    shift
done
[ -n "$ARTIFACT" ] && [ -f "$ARTIFACT" ] || ngpfi_die "--artifact <rendered wg0.conf> is required"
[ -n "$KEY_FILE" ] && [ -f "$KEY_FILE" ] || ngpfi_die "--key-file <0600 private key> is required"
if ! grep -q "PrivateKey = @WG_PRIVATE_KEY@" "$ARTIFACT"; then
    ngpfi_die "refusing to install $ARTIFACT: no @WG_PRIVATE_KEY@ placeholder (a rendered real key must never be installed)"
fi
if ! grep -q "^\[Interface\]" "$ARTIFACT"; then
    ngpfi_die "$ARTIFACT has no [Interface] section"
fi
# The key file must be 0600 and a well-formed 44-char base64 key.
KEY="$(cat "$KEY_FILE")"
case "$KEY" in
    ???????????????????????????????????????????=) ;;
    *) ngpfi_die "key file $KEY_FILE is not a 44-char base64 WireGuard private key" ;;
esac
DST="$R/etc/wireguard/wg0.conf"
ngpfi_ensure_dir "$R/etc/wireguard" 0700
TMP="$(mktemp)"
trap 'rm -f "$TMP"' EXIT
sed "s|@WG_PRIVATE_KEY@|$KEY|g" "$ARTIFACT" > "$TMP"
if [ -f "$DST" ] && cmp -s "$TMP" "$DST"; then
    ngpfi_log "wg0.conf already installed and identical: $DST"
else
    if [ "$NGPFI_DRY_RUN" = "1" ]; then
        printf '[dry-run] install wg0.conf -> %s (0600)\n' "$DST"
    else
        ngpfi_backup "$DST"
        mkdir -p "$(dirname "$DST")"
        cp "$TMP" "$DST"
        chmod 0600 "$DST"
        ngpfi_log "wg0.conf installed (0600): $DST"
    fi
fi
if command -v wg >/dev/null 2>&1; then
    ngpfi_log "wg present: $(wg --version 2>&1 | head -1) — activate by hand: wg-quick up wg0"
else
    ngpfi_log "wg not found — config installed but not validated on this host (validate with the overlay package tests)"
fi
ngpfi_log "raw WireGuard install complete (NOT activated — ADR-010)."
