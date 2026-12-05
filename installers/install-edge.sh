#!/bin/sh
# NGP-FI Edge Node installer — Phase 1.
# VirtualAP (hostapd/dnsmasq/nftables) + Termux profile + L3 service
# plane (Homedroid/Podroid compose files, Termux proot profile), served
# on 10.20.20.0/24 with split DNS.
# Runs on the rooted Android host (Termux) or against it via adb.
# Idempotent; supports --dry-run and --root <dir> (sandbox: every target
# path is prefixed with the root, so a real run under --root never touches
# the live system).
#
# Usage:
#   install-edge.sh [--config <file>] [--root <dir>] [--dry-run]
# Compose files are validated, never started, by this installer:
# containers start on the node with `docker compose up -d` (Homedroid /
# Podroid) and the proot profile runs inside Termux (see
# layers/l3-service/termux/README.md).
set -eu
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
. "$SCRIPT_DIR/lib/common.sh"

ngpfi_parse_args "$@"
ngpfi_log "NGP-FI edge installer (Phase 1)"
ngpfi_log "arch=$(ngpfi_detect_arch) os=$(ngpfi_detect_os)"
if [ "$NGPFI_DRY_RUN" != "1" ] && [ -z "$NGPFI_ROOT" ] && [ "$(id -u)" -ne 0 ]; then
    ngpfi_warn "not running as root; VirtualAP install will need root"
fi
R="$NGPFI_ROOT"

# --- 1. Directories (preflight) ---
ngpfi_ensure_dir "$NGPFI_STATE_DIR" 0755
ngpfi_ensure_dir "$NGPFI_STATE_DIR/services" 0755
ngpfi_ensure_dir "$R/etc/ngpfi/virtualap" 0755
ngpfi_ensure_dir "$R/etc/hostapd" 0755
ngpfi_ensure_dir "$R/etc/dnsmasq.d" 0755
ngpfi_ensure_dir "$R/etc/nftables.d" 0755
ngpfi_ensure_dir "$R/var/lib/ngpfi/services" 0755
ngpfi_ensure_dir "$R/var/lib/ngpfi/services/homedroid" 0755
ngpfi_ensure_dir "$R/var/lib/ngpfi/services/podroid" 0755
ngpfi_ensure_dir "$R/var/lib/ngpfi/services/termux" 0755

# --- 2. Render + apply (needs the ngpfi binary) ---
NGPFI_BIN="${NGPFI_BIN:-$(command -v ngpfi || true)}"
if [ -z "$NGPFI_BIN" ] && [ -x "$SCRIPT_DIR/../bin/ngpfi" ]; then
    NGPFI_BIN="$SCRIPT_DIR/../bin/ngpfi"
fi
if [ -n "$NGPFI_CONFIG" ]; then
    if [ -x "$NGPFI_BIN" ]; then
        ngpfi_log "applying $NGPFI_CONFIG to root ${R:-/}"
        ngpfi_run "$NGPFI_BIN" apply "$NGPFI_CONFIG" --root "$R"
    else
        ngpfi_warn "ngpfi binary not found (NGPFI_BIN or ./bin/ngpfi) — skipping render/apply; directories only"
    fi
else
    ngpfi_log "no --config supplied — skipping render/apply (run with --config <file> to install artifacts)"
fi

# --- 3. VirtualAP validation ---
HOSTAPD="$R/etc/hostapd/hostapd.conf"
if [ -f "$HOSTAPD" ]; then
    for key in "interface=" "ssid=" "wpa="; do
        grep -q "^$key" "$HOSTAPD" || ngpfi_die "hostapd.conf is missing $key: $HOSTAPD"
    done
    if grep -q "^wpa_passphrase=[^<]" "$HOSTAPD"; then
        ngpfi_die "hostapd.conf renders a passphrase value (must reference the secret file only)"
    fi
    ngpfi_log "hostapd.conf valid: $HOSTAPD"
fi
NFT="$R/etc/nftables.d/ngpfi-edge.nft"
if [ -f "$NFT" ]; then
    ngpfi_validate_nft "$NFT"
fi
DNS="$R/etc/dnsmasq.d/ngpfi-split-dns.conf"
if [ -f "$DNS" ]; then
    if [ "$NGPFI_DRY_RUN" = "1" ]; then
        printf '[dry-run] dnsmasq --test --conf-file=%s\n' "$DNS"
    elif command -v dnsmasq >/dev/null 2>&1; then
        dnsmasq --test --conf-file="$DNS" >/dev/null 2>&1 || ngpfi_die "split DNS failed validation: $DNS"
        ngpfi_log "split DNS validates: $DNS"
    else
        ngpfi_log "dnsmasq not found — split DNS installed but not validated on this host"
    fi
fi

# --- 4. L3 service plane ---
for svc in homedroid podroid; do
    COMPOSE="$R/var/lib/ngpfi/services/$svc/docker-compose.yml"
    if [ -f "$COMPOSE" ]; then
        ngpfi_log "service plane file installed: $COMPOSE"
        if [ "$NGPFI_DRY_RUN" = "1" ]; then
            printf '[dry-run] docker compose -f %s config -q\n' "$COMPOSE"
        elif command -v docker >/dev/null 2>&1 && docker compose version >/dev/null 2>&1; then
            if docker compose -f "$COMPOSE" config -q >/dev/null 2>&1; then
                ngpfi_log "compose file validates: $COMPOSE"
            else
                ngpfi_warn "compose validation failed for $COMPOSE (docker daemon unreachable or file invalid) — start it on the node to confirm"
            fi
        else
            ngpfi_log "docker not present — compose validation deferred to the node"
        fi
    fi
done
TERMUX_PROFILE="$R/var/lib/ngpfi/services/termux/proot-profile.sh"
if [ -f "$TERMUX_PROFILE" ]; then
    if [ "$NGPFI_DRY_RUN" = "1" ]; then
        printf '[dry-run] chmod +x %s\n' "$TERMUX_PROFILE"
    elif [ ! -x "$TERMUX_PROFILE" ]; then
        chmod +x "$TERMUX_PROFILE"
    fi
    ngpfi_log "termux proot profile installed: $TERMUX_PROFILE (run it inside Termux on the node)"
fi

ngpfi_log "edge installer Phase 1 complete."
