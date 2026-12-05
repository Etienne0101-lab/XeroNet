#!/bin/sh
# NGP-FI Gateway Node installer — Phase 0.
# Idempotent; supports --dry-run. Phase 0 scope: preflight + directory
# setup only. Full provisioning (OpenWrt image, policy routing, DTN,
# deadmesh, Reticulum) lands in Phases 1–4 behind their gates.
set -eu
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
. "$SCRIPT_DIR/lib/common.sh"

ngpfi_parse_args "$@"
ngpfi_log "NGP-FI gateway installer (Phase 0: preflight + setup only)"
ngpfi_log "arch=$(ngpfi_detect_arch) os=$(ngpfi_detect_os)"
if [ "$NGPFI_DRY_RUN" != "1" ]; then
    ngpfi_require_root
fi
ngpfi_ensure_dir "$NGPFI_STATE_DIR" 0755
ngpfi_ensure_dir "$NGPFI_STATE_DIR/identities" 0700
ngpfi_ensure_dir /etc/ngpfi 0755
ngpfi_log "gateway preflight directories ready at $NGPFI_STATE_DIR"
ngpfi_log "Phase 1 will add: OpenWrt x86 image, policy routing, split DNS, service plane."
ngpfi_log "gateway installer Phase 0 complete."
