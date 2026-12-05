#!/bin/sh
# VirtualAP generator entrypoint (Phase 1).
# Renders an edge config with `ngpfi render` and copies the VirtualAP
# artifacts (hostapd/dnsmasq/nftables/profile) into a target dir.
# Usage: layers/l2-router/virtualap/generate.sh <config> [out-dir]
#   NGP_BN / ./bin/ngpfi is used when it exists; else `ngpfi` on PATH.
set -eu
CFG="${1:-}"; OUT="${2:-./virtualap-out}"
[ -n "$CFG" ] || { echo "usage: $0 <config> [out-dir]" >&2; exit 1; }
ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
BIN="${NGPFI_BIN:-$ROOT/bin/ngpfi}"
[ -x "$BIN" ] || BIN="$(command -v ngpfi || true)"
[ -n "$BIN" ] || { echo "ngpfi binary not found (build with: make build)" >&2; exit 1; }
TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
"$BIN" render "$CFG" --out "$TMP" >/dev/null
mkdir -p "$OUT"
for node in "$TMP"/en-*; do
    [ -d "$node" ] || continue
    id="$(basename "$node")"
    mkdir -p "$OUT/$id"
    for f in hostapd.conf dnsmasq.conf split-dns.conf nftables.rules virtualap.profile; do
        [ -f "$node/$f" ] && cp "$node/$f" "$OUT/$id/"
    done
done
echo "VirtualAP artifacts in $OUT"
