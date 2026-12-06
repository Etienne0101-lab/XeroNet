#!/bin/sh
# NGP-FI Tailscale installer (Phase 3, ADR-015).
# Checks the tailscale binary + the rendered tailscale-up.sh + the
# 0600 authkey secret file. Validates, never activates: the operator
# runs the up script by hand (ADR-010). No paid dependency: Tailscale
# free tier, or a self-hosted headscale control plane (the up script
# takes --login-server for headscale — see the layer README).
#
# Usage:
#   install-tailscale.sh --script <rendered tailscale-up.sh> --authkey-file <0600 file>
#              [--root <dir>] [--dry-run]
set -eu
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
. "$SCRIPT_DIR/../../../installers/lib/common.sh"

SCRIPT=""; AUTHKEY=""
while [ $# -gt 0 ]; do
    case "$1" in
        --script) shift; SCRIPT="$1" ;;
        --script=*) SCRIPT="${1#--script=}" ;;
        --authkey-file) shift; AUTHKEY="$1" ;;
        --authkey-file=*) AUTHKEY="${1#--authkey-file=}" ;;
        --root) shift; R="$1" ;;
        --root=*) R="${1#--root=}" ;;
        --dry-run) NGPFI_DRY_RUN=1 ;;
        *) ngpfi_die "unknown argument: $1" ;;
    esac
    shift
done
[ -n "$SCRIPT" ] && [ -f "$SCRIPT" ] || ngpfi_die "--script <rendered tailscale-up.sh> is required"
[ -n "$AUTHKEY" ] && [ -f "$AUTHKEY" ] || ngpfi_die "--authkey-file <0600 file> is required (operator-supplied; never in config)"
grep -q "tailscale up --authkey-file" "$SCRIPT" || ngpfi_die "$SCRIPT is not a tailscale up script"
grep -q "tskey-" "$SCRIPT" && ngpfi_die "$SCRIPT contains an auth key value (must reference the secret file only)"
if [ "$NGPFI_DRY_RUN" != "1" ]; then
    chmod 0600 "$AUTHKEY"
fi
if command -v tailscale >/dev/null 2>&1; then
    ngpfi_log "tailscale present: $(tailscale version 2>&1 | head -1) — activate by hand: sh $SCRIPT"
else
    ngpfi_log "tailscale not found — install it (or point the node at headscale), then run the up script by hand"
fi
ngpfi_log "Tailscale install check complete (NOT activated — ADR-010)."
