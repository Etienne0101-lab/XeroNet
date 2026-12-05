#!/bin/sh
# NGP-FI integration test: installer idempotency (Phase 1).
# Two layers:
#   1. --dry-run output is byte-identical across two runs, for all four
#      installers (Phase 0 behaviour, kept).
#   2. REAL runs under a --root sandbox: install-gateway.sh and
#      install-edge.sh run twice against the same sandbox; the filesystem
#      tree must be identical after run 1 and run 2 (no diff), and the
#      second run's apply must report 0 changed. A --root sandbox never
#      touches the live system; nothing here needs hardware or daemons.
#      (nft validation falls back to a structural check where netlink is
#      blocked; dnsmasq/docker validation is skipped with a log line when
#      the tool is absent — the tree comparison does not depend on them.)
# Usage: tests/integration/installers-idempotency.sh
set -eu
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
BIN="$ROOT/bin/ngpfi"
fail=0

# --- layer 1: --dry-run byte-exactness ---
for inst in install-gateway.sh install-edge.sh install-mbn.sh install-controller.sh; do
    out1="$("$ROOT/installers/$inst" --dry-run --state-dir "$ROOT/.tmp-test-state" 2>&1)" || fail=1
    out2="$("$ROOT/installers/$inst" --dry-run --state-dir "$ROOT/.tmp-test-state" 2>&1)" || fail=1
    if [ "$out1" != "$out2" ]; then
        echo "FAIL: $inst --dry-run output differs between runs"
        fail=1
    else
        echo "PASS: $inst --dry-run idempotent"
    fi
done
rm -rf "$ROOT/.tmp-test-state"

# --- layer 2: real runs under --root sandboxes ---
if [ ! -x "$BIN" ]; then
    echo "FAIL: ngpfi binary not found at $BIN (run 'make build' first)"
    exit 1
fi
SB="$(mktemp -d)"
trap 'rm -rf "$SB"' EXIT

snapshot() {
    # deterministic manifest: relative path + sha256, sorted
    (cd "$1" && find . -type f | sort | xargs sha256sum 2>/dev/null)
}

run_real() {
    # $1 = installer, $2 = config, $3 = sandbox subdir, $4 = run number
    NGPFI_BIN="$BIN" "$ROOT/installers/$1" --root "$SB/$3" --config "$ROOT/$2" >"$SB/$3-run$4.log" 2>&1
}

check_tree() {
    # $1 = installer, $2 = config, $3 = sandbox, $@ = files that must exist
    inst="$1"; cfg="$2"; sb="$3"; shift 3
    run_real "$inst" "$cfg" "$sb" 1 || { echo "FAIL: $inst real run 1 failed"; cat "$SB/$sb-run1.log"; return 1; }
    snap1="$(snapshot "$SB/$sb")"
    run_real "$inst" "$cfg" "$sb" 2 || { echo "FAIL: $inst real run 2 failed"; cat "$SB/$sb-run2.log"; return 1; }
    snap2="$(snapshot "$SB/$sb")"
    if [ "$snap1" != "$snap2" ]; then
        echo "FAIL: $inst real runs differ (tree changed on second run)"
        printf '%s\n' "$snap1" >"$SB/$sb-snap1.txt"
        printf '%s\n' "$snap2" >"$SB/$sb-snap2.txt"
        diff "$SB/$sb-snap1.txt" "$SB/$sb-snap2.txt" || true
        return 1
    fi
    if ! grep -q "0 changed" "$SB/$sb-run2.log"; then
        echo "FAIL: $inst second run did not report 0 changed"
        tail -5 "$SB/$sb-run2.log"
        return 1
    fi
    for f in "$@"; do
        if [ ! -e "$SB/$sb/$f" ]; then
            echo "FAIL: $inst did not install $f"
            return 1
        fi
    done
    echo "PASS: $inst real --root runs idempotent (tree identical, 0 changed on run 2)"
    return 0
}

check_tree install-gateway.sh config/profiles/gateway.yaml gw \
    etc/ngpfi/uci/network etc/ngpfi/uci/wireless \
    etc/nftables.d/ngpfi.nft etc/dnsmasq.d/ngpfi-split-dns.conf \
    etc/iproute2/rt_tables.d/ngpfi.conf etc/uci-defaults/50-ngpfi \
    etc/systemd/system/ngpfi-dtn-queue.service \
    etc/wpa_supplicant/wpa_supplicant-wlan0.conf || fail=1

check_tree install-edge.sh config/profiles/edge.yaml edge \
    etc/hostapd/hostapd.conf etc/dnsmasq.d/ngpfi-split-dns.conf \
    etc/nftables.d/ngpfi-edge.nft \
    var/lib/ngpfi/services/homedroid/docker-compose.yml \
    var/lib/ngpfi/services/podroid/docker-compose.yml \
    var/lib/ngpfi/services/termux/proot-profile.sh || fail=1

if [ ! -x "$SB/edge/var/lib/ngpfi/services/termux/proot-profile.sh" ]; then
    echo "FAIL: termux proot-profile.sh is not executable after install"
    fail=1
fi

exit "$fail"
