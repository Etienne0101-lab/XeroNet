#!/bin/sh
# ngpfi-ha-notify — keepalived notify script (Phase 5, ADR-025).
# Called by keepalived (see layers/l2-router/gateway-ha/keepalived.conf.tmpl)
# as: ngpfi-ha-notify <master|backup|fault> <node-id>
# Writes ha-state.json (node, state, virtual_ip, ts) atomically into
# $NGPFI_STATE_DIR so the controller loop, the REST API and the
# /metrics collector can report the current VRRP master. The script
# never touches the network and never changes the VIP — a failure
# here is logged by keepalived and the election is unaffected.
# Exits 0 on success, 2 on bad usage.
# Env: NGPFI_STATE_DIR (default /var/lib/ngpfi),
#      NGPFI_VIRTUAL_IP (default 10.20.0.1).
set -eu
EVENT="${1:-}"
NODE="${2:-}"
case "$EVENT" in
    master) STATE="MASTER" ;;
    backup) STATE="BACKUP" ;;
    fault)  STATE="FAULT" ;;
    *) echo "ngpfi-ha-notify: usage: $0 <master|backup|fault> <node-id>" >&2; exit 2 ;;
esac
[ -n "$NODE" ] || { echo "ngpfi-ha-notify: node-id required" >&2; exit 2; }
STATE_DIR="${NGPFI_STATE_DIR:-/var/lib/ngpfi}"
VIP="${NGPFI_VIRTUAL_IP:-10.20.0.1}"
TS="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
mkdir -p "$STATE_DIR"
TMP="$STATE_DIR/.ha-state.json.tmp.$$"
# Node ids are [a-z0-9-]+ by the config schema, so plain %s is safe
# (no JSON escaping needed).
printf '{\n  "node": "%s",\n  "state": "%s",\n  "virtual_ip": "%s",\n  "ts": "%s"\n}\n' "$NODE" "$STATE" "$VIP" "$TS" > "$TMP"
mv "$TMP" "$STATE_DIR/ha-state.json"
echo "ngpfi-ha-notify: $NODE $STATE (vip $VIP) at $TS"
