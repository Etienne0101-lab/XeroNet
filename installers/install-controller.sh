#!/bin/sh
# NGP-FI Controller Node installer — Phase 0.
# Idempotent; supports --dry-run. Phase 0 scope: preflight + directory
# setup only. Inventory, renderer service, dashboards, and alerting land
# in Phase 5.
set -eu
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
. "$SCRIPT_DIR/lib/common.sh"

ngpfi_parse_args "$@"
ngpfi_log "NGP-FI controller installer (Phase 0: preflight + setup only)"
ngpfi_log "arch=$(ngpfi_detect_arch) os=$(ngpfi_detect_os)"
if [ "$NGPFI_DRY_RUN" != "1" ] && [ -z "$NGPFI_ROOT" ]; then
    ngpfi_require_root
fi
R="$NGPFI_ROOT"
ngpfi_ensure_dir "$NGPFI_STATE_DIR" 0755
ngpfi_ensure_dir "$NGPFI_STATE_DIR/inventory" 0755
ngpfi_ensure_dir "$NGPFI_STATE_DIR/dashboards" 0755
ngpfi_log "controller preflight directories ready at $NGPFI_STATE_DIR"
ngpfi_log "Phase 5 will add: inventory service, config renderer service, Grafana dashboards, alert rules, web UI."
ngpfi_log "controller installer Phase 0 complete."
