#!/bin/sh
# NGP-FI Gateway Node installer — Phase 5.
# Full provisioning: OpenWrt x86 image handling + UCI bundle apply,
# policy-routing tables, nftables ruleset install (default-deny),
# health-probe daemon unit (Phase 2, real — NOT enabled here),
# DTN queue + deadmesh units (Phase 4, real — NOT enabled here; the
# failover daemon manages them), split DNS, optional Wi-Fi client
# interface (optimizer), L5 overlay artifacts (Phase 3 — validated,
# never activated), DTN hook script install (Phase 4), HA notify
# script install (Phase 5, ADR-025).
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
ngpfi_log "NGP-FI gateway installer (Phase 3)"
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

# --- 8. Units: health-probe is real (Phase 2 daemon); DTN + deadmesh
#     are real in Phase 4 (dtn serve + the SOCKS5 bridge, managed by
#     the failover daemon — never enabled by hand, ADR-010/021).
#     Enable the prober by hand once provisioned:
#       systemctl enable --now ngpfi-health-probe.service
for unit in health-probe dtn-queue deadmesh; do
    if [ -f "$R/etc/systemd/system/ngpfi-$unit.service" ]; then
        case "$unit" in
            health-probe)
                ngpfi_log "unit installed (real daemon — NOT enabled; enable with: systemctl enable --now ngpfi-health-probe.service): ngpfi-$unit.service"
                ;;
            dtn-queue)
                ngpfi_log "unit installed (real DTN service — NOT enabled; the failover daemon manages it, see docs/operations-runbook.md): ngpfi-$unit.service"
                ;;
            deadmesh)
                ngpfi_log "unit installed (real deadmesh bridge — NOT enabled; the failover daemon starts it only on P4, ADR-021): ngpfi-$unit.service"
                ;;
        esac
    fi
done

# --- 9. Wi-Fi client interface (optional; optimizer uplink, Phase 2) ---
if [ -f "$R/etc/ngpfi/uci/wireless" ] && [ -f "$UCI" ]; then
    WLAN_IFACE="$(awk '/config interface .wlan./{wlan=1} wlan && /option ifname/{print $3; exit}' "$UCI" | tr -d "'")"
    SRC="$R/etc/ngpfi/wpa_supplicant-wlan.conf"
    if [ -n "$WLAN_IFACE" ] && [ -f "$SRC" ]; then
        DST="$R/etc/wpa_supplicant/wpa_supplicant-$WLAN_IFACE.conf"
        ngpfi_copy_if_changed "$SRC" "$DST"
        ngpfi_log "Wi-Fi client interface $WLAN_IFACE provisioned (the Phase 2 optimizer attaches it when it selects a network): $DST"
        ngpfi_log "operator step: add network blocks to $NGPFI_STATE_DIR/secrets/wifi-client.conf (0600) — never in config"
        ngpfi_log "operator step: if a portal needs automated re-auth, put the credentials in a separate secret file and reference it as uplink.optimizer.credentials_secret — never in config (see docs/legal-compliance.md)"
    fi
else
    ngpfi_log "no Wi-Fi client interface configured — skipping (gateway without Wi-Fi hardware provisions cleanly)"
fi

# --- 10. L5 overlay (Phase 3): validate the rendered artifacts, never
#     activate. The overlay kind comes from security.wireguard_overlay;
#     artifacts land under etc/ngpfi/<node>/overlay/ after apply.
for ov in "$R"/etc/ngpfi/*/overlay/*; do
    [ -e "$ov" ] || continue
    case "$(basename "$ov")" in
        wg0.conf)
            if grep -q "^\[Interface\]" "$ov" && grep -q "PrivateKey = @WG_PRIVATE_KEY@" "$ov"; then
                ngpfi_log "overlay artifact valid: $ov (raw WireGuard, key placeholder present)"
                ngpfi_log "operator steps: 1) wg genkey > $NGPFI_STATE_DIR/secrets/wg0.key (0600)  2) sh layers/l5-overlay/wireguard/install.sh --artifact $ov --key-file $NGPFI_STATE_DIR/secrets/wg0.key  3) wg-quick up wg0 (by hand)"
            else
                ngpfi_die "overlay artifact failed validation: $ov"
            fi
            ;;
        tailscale-up.sh)
            if grep -q "tailscale up --authkey-file" "$ov"; then
                ngpfi_log "overlay artifact valid: $ov (Tailscale)"
                ngpfi_log "operator steps: 1) put the auth key in $NGPFI_STATE_DIR/secrets/tailscale.authkey (0600)  2) sh layers/l5-overlay/wireguard/install-tailscale.sh --script $ov --authkey-file $NGPFI_STATE_DIR/secrets/tailscale.authkey  3) sh $ov (by hand)"
            else
                ngpfi_die "overlay artifact failed validation: $ov"
            fi
            ;;
        zerotier-join.sh)
            if grep -q "zerotier-cli join @ZEROTIER_NETWORK_ID@" "$ov"; then
                ngpfi_log "overlay artifact valid: $ov (ZeroTier)"
                ngpfi_log "operator steps: 1) sh layers/l5-overlay/zerotier/install.sh --script $ov --network-id <16-hex>  2) zerotier-cli join <16-hex> (by hand)"
            else
                ngpfi_die "overlay artifact failed validation: $ov"
            fi
            ;;
        *)
            ngpfi_log "overlay artifact (unrecognized, left as-is): $ov"
            ;;
    esac
done
if [ -z "$(ls "$R"/etc/ngpfi/*/overlay/ 2>/dev/null)" ]; then
    ngpfi_log "no overlay configured (security.wireguard_overlay none/empty) — skipping"
fi

# --- 11. DTN hook script (Phase 4, ADR-019): the failover daemon
#     calls it on p4-enter / uplink-up / p4-leave. Installed 0755,
#     copy-if-changed (idempotent); the daemon falls back to inline
#     file operations when the script is absent.
HOOK_SRC="$SCRIPT_DIR/../layers/l5-overlay/dtn/dtn-hook.sh"
HOOK_DST="$R/usr/local/lib/ngpfi/dtn-hook.sh"
if [ -f "$HOOK_SRC" ]; then
    ngpfi_ensure_dir "$R/usr/local/lib/ngpfi" 0755
    ngpfi_copy_if_changed "$HOOK_SRC" "$HOOK_DST"
    chmod 0755 "$HOOK_DST" 2>/dev/null || true
    ngpfi_log "DTN hook installed: $HOOK_DST (p4-enter / uplink-up / p4-leave)"
else
    ngpfi_log "DTN hook source missing ($HOOK_SRC) — daemon uses the inline file-op fallback"
fi

# --- 12. HA notify script (Phase 5, ADR-025): keepalived calls it on
#     master/backup/fault transitions; it writes ha-state.json for
#     the controller loop, the API and /metrics. Installed 0755,
#     copy-if-changed (idempotent). Harmless on a single-gateway
#     node — keepalived is only configured when the deployment has
#     two gateways.
NOTIFY_SRC="$SCRIPT_DIR/../layers/l2-router/gateway-ha/ngpfi-ha-notify.sh"
NOTIFY_DST="$R/usr/local/bin/ngpfi-ha-notify"
if [ -f "$NOTIFY_SRC" ]; then
    ngpfi_ensure_dir "$R/usr/local/bin" 0755
    ngpfi_copy_if_changed "$NOTIFY_SRC" "$NOTIFY_DST"
    chmod 0755 "$NOTIFY_DST" 2>/dev/null || true
    ngpfi_log "HA notify script installed: $NOTIFY_DST (keepalived master/backup/fault)"
else
    ngpfi_log "HA notify source missing ($NOTIFY_SRC) — keepalived transitions will not be recorded"
fi

# --- 13. keepalived / VRRP (Phase 5, ADR-025): only when the
#     deployment has two gateways — `ngpfi apply` (step 2) installs
#     keepalived.conf to /etc/keepalived/keepalived.conf and the unit
#     to /etc/systemd/system/ngpfi-keepalived.service. This step
#     installs the keepalived package and validates the config.
#     The package install runs only on a live (non---root) run as
#     root; under --root the operator installs keepalived on the
#     target host by hand (the log says how). A failed or skipped
#     package install never fails the installer — the config is
#     still rendered and validated.
KA_CONF="$R/etc/keepalived/keepalived.conf"
if [ -f "$KA_CONF" ]; then
    if [ -z "$R" ] && [ "$(id -u)" -eq 0 ]; then
        if command -v apt-get >/dev/null 2>&1; then
            ngpfi_log "installing keepalived (apt-get)..."
            if ! apt-get install -y keepalived; then
                ngpfi_warn "apt-get install keepalived failed — install it by hand: apt-get install -y keepalived"
            fi
        elif command -v opkg >/dev/null 2>&1; then
            ngpfi_log "installing keepalived (opkg)..."
            if ! opkg install keepalived; then
                ngpfi_warn "opkg install keepalived failed — install it by hand: opkg install keepalived"
            fi
        else
            ngpfi_warn "no apt-get/opkg found — install keepalived by hand (Debian/Ubuntu: apt-get install -y keepalived; OpenWrt: opkg install keepalived)"
        fi
    else
        ngpfi_log "keepalived package install skipped under --root / non-root — install it on the target host (apt-get install -y keepalived, or opkg install keepalived)"
    fi
    if command -v keepalived >/dev/null 2>&1; then
        if keepalived -t -f "$KA_CONF"; then
            ngpfi_log "keepalived config validated: keepalived -t passed for $KA_CONF"
        else
            ngpfi_die "keepalived -t failed for $KA_CONF"
        fi
    else
        # Structural check (same list as tests/chaos/ha-promotion.py).
        missing=""
        for want in vrrp_instance virtual_router_id priority advert_int virtual_ipaddress preempt notify_master "10.20.0.1"; do
            if ! grep -q "$want" "$KA_CONF"; then
                missing="$missing $want"
            fi
        done
        if [ -n "$missing" ]; then
            ngpfi_die "keepalived.conf is missing:$missing (structural check)"
        fi
        if grep -qE '^[[:space:]]*auth_(pass|type)[[:space:]]' "$KA_CONF"; then
            ngpfi_die "keepalived.conf contains an auth directive (ADR-016)"
        fi
        ngpfi_log "keepalived config structurally valid (keepalived binary absent — structural check only)"
    fi
else
    ngpfi_log "no keepalived.conf installed (single-gateway deployment, or run with --config) — skipping VRRP step"
fi

ngpfi_log "gateway installer Phase 5 complete."
