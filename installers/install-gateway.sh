#!/bin/sh
# NGP-FI Gateway Node installer — Phase 1.
# Full provisioning: OpenWrt x86 image handling + UCI bundle apply,
# policy-routing tables, nftables ruleset install (default-deny),
# health-probe unit, DTN + deadmesh placeholder units (NOT enabled —
# daemons land in Phases 2/4), split DNS, optional Wi-Fi client interface.
# Idempotent; supports --dry-run and --root <dir> (sandbox: every target
# path is prefixed with the root, so a real run under --root never touches
# the live system).
#
# Usage:
#   install-gateway.sh [--config <file>] [--root <dir>] [--dry-run]
#                      [--image <openwrt-image-file> [--image-sha256 <hex>]]
# The installer validates but does NOT activate: the nftables ruleset is
# installed, not loaded (run `nft -f /etc/nftables.d/ngpfi.nft` by hand),
# and the image is verified, not flashed (flash with dd by hand).
# The UCI bundle is applied at first boot by /etc/uci-defaults/50-ngpfi.
set -eu
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
. "$SCRIPT_DIR/lib/common.sh"

ngpfi_parse_args "$@"
ngpfi_log "NGP-FI gateway installer (Phase 1)"
ngpfi_log "arch=$(ngpfi_detect_arch) os=$(ngpfi_detect_os)"
if [ "$NGPFI_DRY_RUN" != "1" ] && [ -z "$NGPFI_ROOT" ]; then
    ngpfi_require_root
fi
R="$NGPFI_ROOT"

# --- 1. Directories (preflight) ---
ngpfi_ensure_dir "$NGPFI_STATE_DIR" 0755
ngpfi_ensure_dir "$NGPFI_STATE_DIR/identities" 0700
ngpfi_ensure_dir "$NGPFI_STATE_DIR/secrets" 0700
ngpfi_ensure_dir "$R/etc/ngpfi" 0755
ngpfi_ensure_dir "$R/etc/ngpfi/uci" 0755
ngpfi_ensure_dir "$R/etc/uci-defaults" 0755
ngpfi_ensure_dir "$R/etc/nftables.d" 0755
ngpfi_ensure_dir "$R/etc/dnsmasq.d" 0755
ngpfi_ensure_dir "$R/etc/systemd/system" 0755
ngpfi_ensure_dir "$R/etc/iproute2/rt_tables.d" 0755
ngpfi_ensure_dir "$R/etc/wpa_supplicant" 0755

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

# --- 3. OpenWrt image handling: verify, record, never flash here ---
if [ -n "$NGPFI_IMAGE" ]; then
    [ -f "$NGPFI_IMAGE" ] || ngpfi_die "OpenWrt image not found: $NGPFI_IMAGE"
    if [ -n "$NGPFI_IMAGE_SHA256" ]; then
        actual="$(sha256sum "$NGPFI_IMAGE" | awk '{print $1}')"
        [ "$actual" = "$NGPFI_IMAGE_SHA256" ] || ngpfi_die "image checksum mismatch for $NGPFI_IMAGE"
        ngpfi_log "OpenWrt image verified: $NGPFI_IMAGE (sha256 ok)"
    else
        ngpfi_log "OpenWrt image present: $NGPFI_IMAGE (no checksum supplied — verify before flashing)"
    fi
    ngpfi_write_if_changed "$R/etc/ngpfi/openwrt-image.ref" "image: $NGPFI_IMAGE
sha256: ${NGPFI_IMAGE_SHA256:-unverified}
"
else
    ngpfi_log "no --image supplied: build the image per layers/l2-router/openwrt-x86/README.md, then re-run with --image <file>"
fi

# --- 4. UCI bundle: validate; apply now only on a live OpenWrt host ---
UCI="$R/etc/ngpfi/uci/network"
if [ -f "$UCI" ]; then
    ngpfi_validate_uci "$UCI" || ngpfi_die "UCI bundle failed validation: $UCI"
    ngpfi_log "UCI bundle valid: $UCI"
    if [ -z "$NGPFI_ROOT" ] && command -v uci >/dev/null 2>&1; then
        if [ "$NGPFI_DRY_RUN" = "1" ]; then
            printf '[dry-run] uci import network < %s; uci commit network\n' "$UCI"
        else
            uci import network < "$UCI" && uci commit network
            ngpfi_log "UCI bundle applied live (uci import network)"
        fi
    else
        ngpfi_log "UCI bundle applies at first boot via /etc/uci-defaults/50-ngpfi"
    fi
    WIRELESS="$R/etc/ngpfi/uci/wireless"
    if [ -f "$WIRELESS" ]; then
        ngpfi_validate_uci "$WIRELESS" || ngpfi_die "UCI wireless bundle failed validation: $WIRELESS"
        ngpfi_log "UCI wireless bundle valid: $WIRELESS (client interface stays disabled until Phase 2)"
    fi
else
    ngpfi_log "no UCI bundle installed (run with --config <file> to render one)"
fi

# --- 5. Policy-routing tables (rt_tables.d) + live ip rules ---
RT="$R/etc/iproute2/rt_tables.d/ngpfi.conf"
ngpfi_write_if_changed "$RT" "100 depin
101 tvws
102 cell
103 lora
"
ngpfi_log "policy-routing tables written: $RT (100 depin, 101 tvws, 102 cell, 103 lora)"
if [ -z "$NGPFI_ROOT" ]; then
    # Live system only: install the fwmark rules idempotently.
    ngpfi_ip_rule 100 0x1 depin
    ngpfi_ip_rule 101 0x2 tvws
    ngpfi_ip_rule 102 0x3 cell
    ngpfi_ip_rule 103 0x4 lora
else
    ngpfi_log "sandbox: ip rules not applied live (tables file only)"
fi

# --- 6. nftables ruleset: validate, install, do NOT load ---
NFT="$R/etc/nftables.d/ngpfi.nft"
if [ -f "$NFT" ]; then
    ngpfi_validate_nft "$NFT"
    ngpfi_log "activate by hand: nft -f /etc/nftables.d/ngpfi.nft (not done by the installer)"
else
    ngpfi_log "no nftables ruleset installed (run with --config <file> to render one)"
fi

# --- 7. Split DNS: validate the drop-in ---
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
else
    ngpfi_log "no split DNS installed (run with --config <file> to render one)"
fi

# --- 8. Units: installed, never enabled (placeholders) ---
for unit in health-probe dtn-queue deadmesh; do
    if [ -f "$R/etc/systemd/system/ngpfi-$unit.service" ]; then
        ngpfi_log "unit installed (NOT enabled — placeholder, daemon lands in Phase 2/4): ngpfi-$unit.service"
    fi
done

# --- 9. Wi-Fi client interface (optional; optimizer uplink, Phase 2) ---
if [ -f "$R/etc/ngpfi/uci/wireless" ] && [ -f "$UCI" ]; then
    WLAN_IFACE="$(awk '/config interface .wlan./{wlan=1} wlan && /option ifname/{print $3; exit}' "$UCI" | tr -d "'")"
    SRC="$R/etc/ngpfi/wpa_supplicant-wlan.conf"
    if [ -n "$WLAN_IFACE" ] && [ -f "$SRC" ]; then
        DST="$R/etc/wpa_supplicant/wpa_supplicant-$WLAN_IFACE.conf"
        ngpfi_copy_if_changed "$SRC" "$DST"
        ngpfi_log "Wi-Fi client interface $WLAN_IFACE provisioned (disabled until the Phase 2 optimizer attaches it): $DST"
        ngpfi_log "operator step: add network blocks to $NGPFI_STATE_DIR/secrets/wifi-client.conf (0600) — never in config"
    fi
else
    ngpfi_log "no Wi-Fi client interface configured — skipping (gateway without Wi-Fi hardware provisions cleanly)"
fi

ngpfi_log "gateway installer Phase 1 complete."
