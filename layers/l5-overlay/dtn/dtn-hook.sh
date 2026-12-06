#!/bin/sh
# NGP-FI DTN hook script (Phase 3 — hooks only, ADR-015).
# The DTN daemon itself lands in Phase 4; this script is the hook
# contract the daemon will call on uplink transitions. It is safe to
# run now (file operations only, idempotent, no daemon required) and
# is wired to the same state files the Phase 2 daemon already owns:
#
#   <state-dir>/dtn-enabled        marker the daemon owns (Phase 2)
#   <state-dir>/dtn-queue.json     bundle queue {bundles: [{id, destination, bytes, queued_at}]}
#   <state-dir>/dtn-flush-requested marker the Phase 4 daemon honors
#
# Usage:
#   dtn-hook.sh <event> [--state-dir <dir>]
#   events: p4-enter | uplink-up | p4-leave
#
# Hook table (ADR-015):
#   p4-enter  -> enable-queue (ensure the queue file exists, empty if new)
#   uplink-up -> flush-queue (drop a flush-requested marker; the daemon
#                drains the queue through `ngpfi dtn flush`)
#   p4-leave  -> disable-queue (remove the flush marker; the queue
#                itself is left intact for the next P4 entry)
set -eu
EVENT="${1:-}"
STATE_DIR="${NGPFI_STATE_DIR:-/var/lib/ngpfi}"
shift 2>/dev/null || true
while [ $# -gt 0 ]; do
    case "$1" in
        --state-dir) shift; STATE_DIR="$1" ;;
        --state-dir=*) STATE_DIR="${1#--state-dir=}" ;;
        *) printf 'dtn-hook: unknown argument: %s\n' "$1" >&2; exit 2 ;;
    esac
    shift
done

log() { printf '[ngpfi dtn-hook] %s\n' "$*" ; }

case "$EVENT" in
    p4-enter)
        mkdir -p "$STATE_DIR"
        if [ ! -f "$STATE_DIR/dtn-queue.json" ]; then
            printf '{"bundles":[]}\n' > "$STATE_DIR/dtn-queue.json"
            log "queue enabled (created empty dtn-queue.json)"
        else
            log "queue already enabled"
        fi
        ;;
    uplink-up)
        mkdir -p "$STATE_DIR"
        touch "$STATE_DIR/dtn-flush-requested"
        log "flush requested (dtn-flush-requested marker set; the DTN daemon drains the queue via 'ngpfi dtn flush')"
        ;;
    p4-leave)
        rm -f "$STATE_DIR/dtn-flush-requested"
        log "queue disabled (flush marker cleared; bundles stay queued for the next P4 entry)"
        ;;
    *)
        printf 'dtn-hook: unknown event: %s (want p4-enter | uplink-up | p4-leave)\n' "$EVENT" >&2
        exit 2
        ;;
esac
