#!/bin/sh
# NGP-FI Mesh Backbone Node installer — Phase 3.
# Full MBN provisioning: HaLow HAT + BATMAN-adv, LoRa HAT + Meshtastic,
# Reticulum transport + identity management, gate-node advertisement.
# Idempotent; supports --dry-run and --root <dir> (sandbox: every target
# path is prefixed with the root, so a real run under --root never touches
# the live system).
#
# Usage:
#   install-mbn.sh [--config <file>] [--root <dir>] [--dry-run]
#
# The installer installs + validates, never activates (ADR-010): the
# nftables/BATMAN-adv bring-up is installed as mesh-up.sh (run it by
# hand), rnsd is installed as a unit but NOT enabled, and the LoRa
# bridge is installed but not started. Identity: generated once with
# the real `rnid -g` (Reticulum tooling) on first install, stored 0600,
# never logged — if no Reticulum tooling is present, generation is
# deferred to first boot (rnsd creates its transport identity then)
# and the installer says so plainly instead of fabricating a file.
set -eu
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
. "$SCRIPT_DIR/lib/common.sh"

ngpfi_parse_args "$@"
ngpfi_log "NGP-FI mesh backbone installer (Phase 3)"
ngpfi_log "arch=$(ngpfi_detect_arch) os=$(ngpfi_detect_os)"
if [ "$NGPFI_DRY_RUN" != "1" ] && [ -z "$NGPFI_ROOT" ]; then
    ngpfi_require_root
fi
R="$NGPFI_ROOT"

# --- 1. Directories (preflight) ---
ngpfi_ensure_dir "$NGPFI_STATE_DIR" 0755
ngpfi_ensure_dir "$NGPFI_STATE_DIR/mesh" 0755
ngpfi_ensure_dir "$NGPFI_STATE_DIR/secrets" 0700
ngpfi_ensure_dir "$NGPFI_STATE_DIR/identities" 0700
ngpfi_ensure_dir "$R/etc/ngpfi" 0755
ngpfi_ensure_dir "$R/etc/reticulum" 0755
ngpfi_ensure_dir "$R/etc/systemd/system" 0755
ngpfi_ensure_dir "$R/usr/local/bin" 0755

# --- 2. Render + apply (needs the ngpfi binary) ---
NGPFI_BIN="${NGPFI_BIN:-$(command -v ngpfi || true)}"
if [ -z "$NGPFI_BIN" ] && [ -x "$SCRIPT_DIR/../bin/ngpfi" ]; then
    NGPFI_BIN="$SCRIPT_DIR/../bin/ngpfi"
fi
NODE_ID=""
if [ -n "$NGPFI_CONFIG" ]; then
    if [ -x "$NGPFI_BIN" ]; then
        ngpfi_log "applying $NGPFI_CONFIG to root ${R:-/}"
        ngpfi_run "$NGPFI_BIN" apply "$NGPFI_CONFIG" --root "$R"
        # The node id is the first mbn-* node in the config (the node
        # being provisioned). Used to locate its rendered artifacts.
        NODE_ID="$(awk '/- id: mbn-/{print $3; exit}' "$NGPFI_CONFIG" | tr -d ' ')"
    else
        ngpfi_warn "ngpfi binary not found (NGPFI_BIN or ./bin/ngpfi) — skipping render/apply; directories only"
    fi
else
    ngpfi_log "no --config supplied — skipping render/apply (run with --config <file> to install artifacts)"
fi
if [ -z "$NODE_ID" ]; then
    NODE_ID="mbn-01"
fi
ART="$R/etc/ngpfi/$NODE_ID"
ngpfi_log "provisioning node $NODE_ID (artifacts: $ART)"

# --- 3. HaLow HAT + BATMAN-adv: validate the rendered command set ---
HALOW_IFACE="halow0"
if [ -f "$ART/halow.conf" ]; then
    if grep -q "interface: $HALOW_IFACE" "$ART/halow.conf" && grep -q "mesh join ngpfi-mesh" "$ART/halow.conf"; then
        ngpfi_log "HaLow config valid: $ART/halow.conf (interface $HALOW_IFACE, mesh ngpfi-mesh)"
    else
        ngpfi_die "HaLow config failed validation: $ART/halow.conf"
    fi
    if ! ls /sys/class/net/$HALOW_IFACE >/dev/null 2>&1; then
        ngpfi_warn "no $HALOW_IFACE interface detected (HaLow HAT absent?) — config installed; the §9 emulator is the test stand-in, real hardware swaps in by config (ADR-005)"
    fi
else
    ngpfi_log "no HaLow config installed (run with --config <file> to render one)"
fi
if [ -f "$ART/batman-adv.conf" ]; then
    # Every line must be a batctl command (same grammar as the adapter test).
    BAD="$(grep -v -e '^[[:space:]]*#' -e '^[[:space:]]*$' "$ART/batman-adv.conf" | grep -v -E '^batctl (if add [^ ]+|gw_mode (server|off|client)|orig_interval [0-9]+|hop_penalty [0-9]+|gw_sel_class [0-9]+|multicast_mode [01])$' || true)"
    if [ -n "$BAD" ]; then
        printf '%s\n' "$BAD" >&2
        ngpfi_die "BATMAN-adv config failed validation: $ART/batman-adv.conf"
    fi
    ngpfi_log "BATMAN-adv config valid: $ART/batman-adv.conf"
    if command -v batctl >/dev/null 2>&1; then
        ngpfi_log "batctl present: $(batctl -v 2>&1 | head -1)"
    else
        ngpfi_log "batctl not found — bring-up is by mesh-up.sh on the target (validated structurally here)"
    fi
fi

# --- 4. Mesh bring-up script: install executable, never run it ---
if [ -f "$ART/mesh-up.sh" ]; then
    ngpfi_copy_if_changed "$ART/mesh-up.sh" "$R/usr/local/bin/ngpfi-mesh-up"
    if [ "$NGPFI_DRY_RUN" != "1" ]; then
        chmod 0755 "$R/usr/local/bin/ngpfi-mesh-up"
    else
        printf '[dry-run] chmod 0755 %s\n' "$R/usr/local/bin/ngpfi-mesh-up"
    fi
    if sh -n "$R/usr/local/bin/ngpfi-mesh-up" 2>/dev/null || [ "$NGPFI_DRY_RUN" = "1" ]; then
        ngpfi_log "mesh bring-up script installed (NOT run — ADR-010; run by hand: sh /usr/local/bin/ngpfi-mesh-up): $R/usr/local/bin/ngpfi-mesh-up"
    else
        ngpfi_die "mesh bring-up script failed syntax check: $R/usr/local/bin/ngpfi-mesh-up"
    fi
fi

# --- 5. LoRa HAT + Meshtastic: validate the channel config ---
if [ -f "$ART/meshtastic-channel.yaml" ]; then
    if grep -q "modem_preset: LONG_FAST" "$ART/meshtastic-channel.yaml" && grep -q "region: US" "$ART/meshtastic-channel.yaml"; then
        ngpfi_log "Meshtastic channel config valid: $ART/meshtastic-channel.yaml (LONG_FAST, US)"
    else
        ngpfi_die "Meshtastic channel config failed validation: $ART/meshtastic-channel.yaml"
    fi
    if ! grep -q "psk: <see /var/lib/ngpfi/secrets/meshtastic.psk>" "$ART/meshtastic-channel.yaml"; then
        ngpfi_die "Meshtastic channel config renders a PSK value (must reference the secrets file only)"
    fi
    PSK_FILE="$NGPFI_STATE_DIR/secrets/meshtastic.psk"
    if [ ! -f "$PSK_FILE" ]; then
        ngpfi_log "no Meshtastic PSK yet at $PSK_FILE — operator step: put the base64 PSK there (0600) before applying the channel (see layers/l1-mesh/lora/README.md)"
    else
        if [ "$NGPFI_DRY_RUN" != "1" ]; then
            chmod 0600 "$PSK_FILE"
        fi
        ngpfi_log "Meshtastic PSK present (0600): $PSK_FILE"
    fi
    if [ ! -e /dev/ttyUSB0 ]; then
        ngpfi_warn "no /dev/ttyUSB0 detected (LoRa HAT absent?) — config installed; the §9 emulator is the test stand-in"
    fi
else
    ngpfi_log "no Meshtastic config installed (run with --config <file> to render one)"
fi

# --- 6. Reticulum: install the real config, generate the identity ---
# The node identity file (security.reticulum.identity_path, default
# /var/lib/ngpfi/reticulum) is the node's long-lived RNS identity,
# distinct from rnsd's transport identity (which rnsd manages itself
# under the config dir). Generated once with the real `rnid -g`,
# stored 0600, never logged — not even its hash.
IDENTITY_PATH="${NGPFI_RETICULUM_IDENTITY:-/var/lib/ngpfi/reticulum}"
if [ -n "$NGPFI_ROOT" ]; then
    IDENTITY_PATH="$R$IDENTITY_PATH"
fi
if [ -f "$ART/reticulum.conf" ]; then
    # Install as the RNS config file (/etc/reticulum/config — the
    # configdir RNS reads by default).
    ngpfi_copy_if_changed "$ART/reticulum.conf" "$R/etc/reticulum/config"
    ngpfi_log "Reticulum config installed: $R/etc/reticulum/config"
    if command -v rnsd >/dev/null 2>&1; then
        ngpfi_log "rnsd present: $(rnsd --version 2>&1 | head -1) (config parse validation is the adapter test: tests/e2e/mesh-adapter.py)"
    else
        ngpfi_log "rnsd not found — Reticulum config installed but not parse-checked on this host (validate with the adapter test: tests/e2e/mesh-adapter.py)"
    fi
else
    ngpfi_log "no Reticulum config installed (run with --config <file> to render one)"
fi
if [ -f "$IDENTITY_PATH" ]; then
    if [ "$NGPFI_DRY_RUN" != "1" ]; then
        chmod 0600 "$IDENTITY_PATH"
    fi
    ngpfi_log "Reticulum identity already present (0600, not regenerated): $IDENTITY_PATH"
elif command -v rnid >/dev/null 2>&1; then
    ngpfi_log "generating Reticulum identity with rnid (first boot; stored 0600, never logged)..."
    if [ "$NGPFI_DRY_RUN" = "1" ]; then
        printf '[dry-run] rnid -g %s && chmod 0600 %s\n' "$IDENTITY_PATH" "$IDENTITY_PATH"
    else
        mkdir -p "$(dirname "$IDENTITY_PATH")"
        rnid -g "$IDENTITY_PATH" >/dev/null 2>&1 || ngpfi_die "rnid failed to generate the identity"
        chmod 0600 "$IDENTITY_PATH"
        ngpfi_log "Reticulum identity generated (0600): $IDENTITY_PATH"
    fi
else
    ngpfi_log "no Reticulum tooling (rnid/rnsd) on this host — identity generation deferred to first boot (rnsd creates its transport identity then; run 'rnid -g $IDENTITY_PATH' once Reticulum is installed)"
fi

# --- 7. LoRa serial bridge: install the real-hardware adapter ---
BRIDGE_SRC="$SCRIPT_DIR/../layers/l1-mesh/lora/lora-serial-bridge.py"
if [ -f "$BRIDGE_SRC" ]; then
    ngpfi_copy_if_changed "$BRIDGE_SRC" "$R/usr/local/bin/ngpfi-lora-bridge"
    if [ "$NGPFI_DRY_RUN" != "1" ]; then
        chmod 0755 "$R/usr/local/bin/ngpfi-lora-bridge"
    else
        printf '[dry-run] chmod 0755 %s\n' "$R/usr/local/bin/ngpfi-lora-bridge"
    fi
    if [ "$NGPFI_DRY_RUN" != "1" ] && command -v python3 >/dev/null 2>&1; then
        python3 -m py_compile "$R/usr/local/bin/ngpfi-lora-bridge" 2>/dev/null || ngpfi_warn "LoRa bridge failed py_compile (syntax error — fix layers/l1-mesh/lora/lora-serial-bridge.py)"
        ngpfi_log "LoRa serial bridge installed: $R/usr/local/bin/ngpfi-lora-bridge"
    else
        ngpfi_log "LoRa serial bridge installed (not compile-checked here): $R/usr/local/bin/ngpfi-lora-bridge"
    fi
fi

# --- 8. Gate advertisement: report what this node will advertise ---
if [ -f "$ART/gate-advertisement.conf" ]; then
    if grep -q "gate_advertise: true" "$ART/gate-advertisement.conf"; then
        ngpfi_log "gate advertisement: ON — this MBN has an uplink and will advertise Internet reachability (batctl gw_mode server)"
    else
        ngpfi_log "gate advertisement: OFF — this MBN has no uplink (batctl gw_mode off)"
    fi
fi

# --- 9. Units: rnsd is real; installed, NOT enabled (ADR-010) ---
# The rnsd path rewrite is applied to a TEMP copy first and the FINAL
# bytes are compared: rewriting the installed file in place after the
# copy made every second run see a difference (rendered ExecStart
# /usr/local/bin/rnsd vs installed <venv>/rnsd), back the file up and
# rewrite it again — the installer was not idempotent when rnsd lives
# outside /usr/local/bin (e.g. the RNS venv).
if [ -f "$ART/ngpfi-reticulum.service" ]; then
    DST="$R/etc/systemd/system/ngpfi-reticulum.service"
    SRC="$ART/ngpfi-reticulum.service"
    TMP_UNIT=""
    # Rewrite the rnsd path when it lives elsewhere (pip --user).
    if command -v rnsd >/dev/null 2>&1; then
        RNSD="$(command -v rnsd)"
        if [ "$RNSD" != "/usr/local/bin/rnsd" ]; then
            TMP_UNIT="$(mktemp)"
            sed "s|ExecStart=/usr/local/bin/rnsd|ExecStart=$RNSD|" "$SRC" > "$TMP_UNIT"
            SRC="$TMP_UNIT"
            ngpfi_log "rnsd unit ExecStart rewritten to $RNSD"
        fi
    fi
    ngpfi_copy_if_changed "$SRC" "$DST"
    [ -n "$TMP_UNIT" ] && rm -f "$TMP_UNIT"
    ngpfi_log "unit installed (NOT enabled — enable with: systemctl enable --now ngpfi-reticulum.service): $DST"
fi

# --- 10. L5 overlay (Phase 3): validate the rendered artifacts, never
#     activate. The overlay kind comes from security.wireguard_overlay;
#     MBNs render the same overlay artifacts as the gateway (ADR-015) and
#     they land under etc/ngpfi/<node>/overlay/ after apply. ---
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

ngpfi_log "mesh backbone installer Phase 3 complete."
ngpfi_log "operator steps to go live: 1) sh /usr/local/bin/ngpfi-mesh-up  2) systemctl enable --now ngpfi-reticulum.service"
