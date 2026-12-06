#!/bin/sh
# NGP-FI ZeroTier installer (Phase 3, ADR-015).
# Checks the zerotier-cli binary + the rendered zerotier-join.sh +
# the network id (16 lowercase hex, from --network-id or a 0600 secret
# file). Validates, never activates: the operator runs the join script
# by hand (ADR-010). ZeroTier free tier; no paid dependency.
#
# Usage:
#   install.sh --script <rendered zerotier-join.sh> [--network-id <16-hex>]
#              [--network-id-file <0600 file>] [--root <dir>] [--dry-run]
set -eu
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
. "$SCRIPT_DIR/../../../installers/lib/common.sh"

SCRIPT=""; NETID=""; NETID_FILE=""
while [ $# -gt 0 ]; do
    case "$1" in
        --script) shift; SCRIPT="$1" ;;
        --script=*) SCRIPT="${1#--script=}" ;;
        --network-id) shift; NETID="$1" ;;
        --network-id=*) NETID="${1#--network-id=}" ;;
        --network-id-file) shift; NETID_FILE="$1" ;;
        --network-id-file=*) NETID_FILE="${1#--network-id-file=}" ;;
        --root) shift; R="$1" ;;
        --root=*) R="${1#--root=}" ;;
        --dry-run) NGPFI_DRY_RUN=1 ;;
        *) ngpfi_die "unknown argument: $1" ;;
    esac
    shift
done
[ -n "$SCRIPT" ] && [ -f "$SCRIPT" ] || ngpfi_die "--script <rendered zerotier-join.sh> is required"
grep -q "zerotier-cli join @ZEROTIER_NETWORK_ID@" "$SCRIPT" || ngpfi_die "$SCRIPT is not a zerotier join script"
if [ -n "$NETID_FILE" ]; then
    [ -f "$NETID_FILE" ] || ngpfi_die "network id file not found: $NETID_FILE"
    NETID="$(cat "$NETID_FILE")"
    if [ "$NGPFI_DRY_RUN" != "1" ]; then
        chmod 0600 "$NETID_FILE"
    fi
fi
if [ -n "$NETID" ]; then
    case "$NETID" in
        ????????????????) ;;
        *) ngpfi_die "network id must be 16 lowercase hex characters" ;;
    esac
    case "$NETID" in
        *[!0-9a-f]*) ngpfi_die "network id must be 16 lowercase hex characters" ;;
    esac
    ngpfi_log "ZeroTier network id supplied (16 hex) — join by hand: zerotier-cli join $NETID"
else
    ngpfi_log "no network id supplied — operator step: zerotier-cli join <16-hex network id> by hand"
fi
if command -v zerotier-cli >/dev/null 2>&1; then
    ngpfi_log "zerotier-cli present — activate by hand: sh $SCRIPT (with the network id substituted)"
else
    ngpfi_log "zerotier-cli not found — install ZeroTier, then join by hand"
fi
ngpfi_log "ZeroTier install check complete (NOT activated — ADR-010)."
