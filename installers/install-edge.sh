#!/bin/sh
# NGP-FI Edge Node installer — Phase 0.
# Idempotent; supports --dry-run. Phase 0 scope: preflight + directory
# setup only. VirtualAP, Homedroid/Podroid, and split DNS land in Phase 1.
# Runs on the rooted Android host (Termux) or against it via adb.
set -eu
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
. "$SCRIPT_DIR/lib/common.sh"

ngpfi_parse_args "$@"
ngpfi_log "NGP-FI edge installer (Phase 0: preflight + setup only)"
ngpfi_log "arch=$(ngpfi_detect_arch) os=$(ngpfi_detect_os)"
if [ "$NGPFI_DRY_RUN" != "1" ] && [ "$(id -u)" -ne 0 ]; then
    ngpfi_warn "not running as root; VirtualAP install (Phase 1) will need root"
fi
ngpfi_ensure_dir "$NGPFI_STATE_DIR" 0755
ngpfi_ensure_dir "$NGPFI_STATE_DIR/services" 0755
ngpfi_log "edge preflight directories ready at $NGPFI_STATE_DIR"
ngpfi_log "Phase 1 will add: VirtualAP (hostapd/dnsmasq/nftables), Homedroid, Podroid, split DNS."
ngpfi_log "edge installer Phase 0 complete."
