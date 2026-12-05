#!/bin/sh
# NGP-FI Mesh Backbone Node installer — Phase 0.
# Idempotent; supports --dry-run. Phase 0 scope: preflight + directory
# setup only. HaLow/BATMAN-adv, LoRa/Meshtastic, and Reticulum land in
# Phase 3.
set -eu
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
. "$SCRIPT_DIR/lib/common.sh"

ngpfi_parse_args "$@"
ngpfi_log "NGP-FI mesh backbone installer (Phase 0: preflight + setup only)"
ngpfi_log "arch=$(ngpfi_detect_arch) os=$(ngpfi_detect_os)"
if [ "$NGPFI_DRY_RUN" != "1" ] && [ -z "$NGPFI_ROOT" ]; then
    ngpfi_require_root
fi
R="$NGPFI_ROOT"
ngpfi_ensure_dir "$NGPFI_STATE_DIR" 0755
ngpfi_ensure_dir "$NGPFI_STATE_DIR/mesh" 0755
ngpfi_log "mesh backbone preflight directories ready at $NGPFI_STATE_DIR"
ngpfi_log "Phase 3 will add: HaLow HAT + BATMAN-adv, LoRa HAT + Meshtastic, Reticulum transport."
ngpfi_log "mesh backbone installer Phase 0 complete."
