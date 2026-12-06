#!/bin/sh
# NGP-FI Controller Node installer — Phase 5.
# Idempotent; supports --dry-run and --root <dir>.
#
# What it installs (Phase 5, ADR-023/024/028):
#   1. Preflight directories (Phase 0): $NGPFI_STATE_DIR, inventory/,
#      dashboards/.
#   2. Rendered controller artifacts (needs the ngpfi binary +
#      --config): inventory.json + playbook.yml into
#      $NGPFI_STATE_DIR/inventory/, the two Grafana dashboards into
#      $NGPFI_STATE_DIR/dashboards/, alert-rules.yml into
#      /etc/prometheus/rules.d/ngpfi.yml.
#   3. Grafana provisioning (config only — the Grafana and Prometheus
#      packages are installed by the operator, O-3): datasource
#      ngpfi-prom (Prometheus at http://localhost:9090) and a dashboard
#      provider pointing at $NGPFI_STATE_DIR/dashboards/.
#   4. Alert rules validated with `promtool check rules` when promtool
#      is available (warning, never fatal, when it is absent).
#   5. ngpfi-controller.service — runs `ngpfi daemon --controller
#      --config /etc/ngpfi/ngpfi.yaml`. Installed, NEVER enabled
#      (ADR-010); enable by hand once Prometheus + Grafana are up.
#      The deployment config is copied to /etc/ngpfi/ngpfi.yaml when
#      --config is supplied.
#
# Usage:
#   install-controller.sh [--config <file>] [--root <dir>] [--dry-run]
set -eu
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
. "$SCRIPT_DIR/lib/common.sh"

ngpfi_parse_args "$@"
ngpfi_log "NGP-FI controller installer (Phase 5)"
ngpfi_log "arch=$(ngpfi_detect_arch) os=$(ngpfi_detect_os)"
if [ "$NGPFI_DRY_RUN" != "1" ] && [ -z "$NGPFI_ROOT" ]; then
    ngpfi_require_root
fi
R="$NGPFI_ROOT"

# --- 1. Directories (preflight) ---
ngpfi_ensure_dir "$NGPFI_STATE_DIR" 0755
ngpfi_ensure_dir "$NGPFI_STATE_DIR/inventory" 0755
ngpfi_ensure_dir "$NGPFI_STATE_DIR/dashboards" 0755
ngpfi_ensure_dir "$R/etc/ngpfi" 0755
ngpfi_ensure_dir "$R/etc/prometheus/rules.d" 0755
ngpfi_ensure_dir "$R/etc/grafana/provisioning/datasources" 0755
ngpfi_ensure_dir "$R/etc/grafana/provisioning/dashboards" 0755
ngpfi_ensure_dir "$R/etc/systemd/system" 0755

# --- 2. Render + install controller artifacts (needs ngpfi + --config) ---
NGPFI_BIN="${NGPFI_BIN:-$(command -v ngpfi || true)}"
if [ -z "$NGPFI_BIN" ] && [ -x "$SCRIPT_DIR/../bin/ngpfi" ]; then
    NGPFI_BIN="$SCRIPT_DIR/../bin/ngpfi"
fi
if [ -n "$NGPFI_CONFIG" ]; then
    if [ "$NGPFI_DRY_RUN" = "1" ]; then
        ngpfi_log "[dry-run] would render $NGPFI_CONFIG and install inventory, dashboards, alert rules"
    elif [ -x "$NGPFI_BIN" ]; then
        # The service reads the deployment config from a fixed path.
        ngpfi_copy_if_changed "$NGPFI_CONFIG" "$R/etc/ngpfi/ngpfi.yaml"
        ngpfi_log "deployment config installed: $R/etc/ngpfi/ngpfi.yaml"
        # Render into a temp dir, then install the controller node's
        # artifacts (copy-if-changed: idempotent).
        RENDER_DIR="$(mktemp -d)"
        trap 'rm -rf "$RENDER_DIR"' EXIT INT TERM
        ngpfi_run "$NGPFI_BIN" render "$NGPFI_CONFIG" --out "$RENDER_DIR"
        CN_NODE=""
        for d in "$RENDER_DIR"/*/; do
            node="$(basename "$d")"
            case "$node" in
                cn-*) CN_NODE="$node" ;;
            esac
        done
        if [ -z "$CN_NODE" ]; then
            ngpfi_die "render produced no controller node (no cn-* directory under $RENDER_DIR)"
        fi
        ngpfi_log "controller node: $CN_NODE"
        for f in inventory.json playbook.yml; do
            ngpfi_copy_if_changed "$RENDER_DIR/$CN_NODE/$f" "$NGPFI_STATE_DIR/inventory/$f"
        done
        for f in grafana/ngpfi-uplink.json grafana/ngpfi-dtn-deadmesh.json; do
            ngpfi_copy_if_changed "$RENDER_DIR/$CN_NODE/$f" "$NGPFI_STATE_DIR/dashboards/$(basename "$f")"
        done
        ngpfi_copy_if_changed "$RENDER_DIR/$CN_NODE/alert-rules.yml" "$R/etc/prometheus/rules.d/ngpfi.yml"
        ngpfi_log "controller artifacts installed (inventory, dashboards, alert rules)"
    else
        ngpfi_warn "ngpfi binary not found (NGPFI_BIN or ./bin/ngpfi) — skipping render/install; directories only"
    fi
else
    ngpfi_log "no --config supplied — skipping render/install (run with --config <file> to install artifacts)"
fi

# --- 3. Grafana provisioning (config only; packages are the
#     operator's, O-3) ---
# Datasource: Prometheus on the controller itself (the daemon's
# /metrics is scraped by Prometheus, not by Grafana directly).
ngpfi_write_if_changed "$R/etc/grafana/provisioning/datasources/ngpfi.yaml" '# NGP-FI generated provisioning — DO NOT EDIT BY HAND
# Regenerate with: installers/install-controller.sh (Phase 5, ADR-028).
apiVersion: 1
datasources:
  - name: ngpfi-prom
    uid: ngpfi-prom
    type: prometheus
    access: proxy
    url: http://localhost:9090
    isDefault: true
    editable: false
'
# Dashboard provider: the rendered dashboards installed in step 2.
# The path is the live state-dir path (no $R prefix — Grafana reads
# it on the live host, not under the installer sandbox).
ngpfi_write_if_changed "$R/etc/grafana/provisioning/dashboards/ngpfi.yaml" "# NGP-FI generated provisioning — DO NOT EDIT BY HAND
# Regenerate with: installers/install-controller.sh (Phase 5, ADR-028).
apiVersion: 1
providers:
  - name: ngpfi
    type: file
    disableDeletion: false
    updateIntervalSeconds: 30
    allowUiUpdates: true
    options:
      path: $NGPFI_STATE_DIR/dashboards
      foldersFromFilesStructure: false
"
ngpfi_log "Grafana provisioning installed (datasource ngpfi-prom, dashboard provider $NGPFI_STATE_DIR/dashboards)"

# --- 4. Validate the alert rules with promtool when available ---
if [ -f "$R/etc/prometheus/rules.d/ngpfi.yml" ]; then
    if command -v promtool >/dev/null 2>&1; then
        if ngpfi_run promtool check rules "$R/etc/prometheus/rules.d/ngpfi.yml"; then
            ngpfi_log "alert rules validated: promtool check rules passed"
        else
            ngpfi_die "promtool check rules failed for $R/etc/prometheus/rules.d/ngpfi.yml"
        fi
    else
        ngpfi_warn "promtool not found — alert rules not validated (install prometheus, then run: promtool check rules $R/etc/prometheus/rules.d/ngpfi.yml)"
    fi
fi

# --- 5. Controller service unit (installed, NEVER enabled — ADR-010) ---
ngpfi_write_if_changed "$R/etc/systemd/system/ngpfi-controller.service" '# NGP-FI controller service (Phase 5, ADR-023).
# Runs the daemon with the controller loop (inventory, health
# aggregation, alerting) plus the REST API + web UI on 127.0.0.1:9100.
# Installed but NOT enabled — enable by hand once Prometheus +
# Grafana are installed and the dashboards are provisioned (ADR-010):
#   systemctl enable --now ngpfi-controller.service
[Unit]
Description=NGP-FI controller (daemon + controller loop)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/local/bin/ngpfi daemon --controller --config /etc/ngpfi/ngpfi.yaml
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
'
ngpfi_log "controller service installed (NOT enabled — ADR-010): $R/etc/systemd/system/ngpfi-controller.service"

ngpfi_log "controller installer Phase 5 complete."
ngpfi_log "$NGPFI_CHANGED changed"
ngpfi_log "operator steps: 1) install prometheus + grafana (packages are the operator's, O-3)  2) promtool check rules /etc/prometheus/rules.d/ngpfi.yml  3) systemctl enable --now ngpfi-controller.service"
