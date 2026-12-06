# DTN hooks — Phase 4 (daemon live)

The hook contract Phase 3 defined is now wired into the Phase 4
daemon (`cli/internal/daemon`): on tier transitions the daemon calls
the hook script, then performs the DTN action itself (bridge start /
immediate flush / bridge stop). A hook failure is logged, never
fatal — the marker/queue state is the source of truth, the hook is a
signal.

## Hook table

| Event | Hook | Effect |
|---|---|---|
| `p4-enter` | enable-queue | Ensure `<state-dir>/dtn-queue.json` exists (empty if new). The daemon starts queueing bundles that cannot be delivered over P1–P3. |
| `uplink-up` | flush-queue | Drop a `<state-dir>/dtn-flush-requested` marker. The daemon then flushes the queue immediately (before the `p4-leave` hook runs) through the sink transport, and records each delivery in `dtn-deliveries.jsonl`. |
| `p4-leave` | disable-queue | Remove the flush marker. Bundles stay queued for the next P4 entry — nothing is dropped on leaving deadmesh. |

Events come from the failover daemon's tier transitions (Phase 2):
P4 is entered when P1–P3 are all DOWN (the daemon writes the
`dtn-enabled` marker), and left when any of P1–P3 recovers
(`uplink-up`).

## Queue file format

`dtn-queue.json` (validated by `cli/internal/overlay.ValidateDTNQueue`):

```json
{"bundles": [{"id": "b-000001", "destination": "mbn-02", "bytes": 2048, "queued_at": "2026-12-05T22:00:00Z", "priority": "bulk", "seq": 1}]}
```

`id` is unique within the queue (`b-%06d` from the store sequence);
`destination` is a node id or a Reticulum destination hash; `bytes`
is the bundle size; `queued_at` is RFC 3339; `priority` is one of
`interactive` / `bulk` / `background` (absent reads as `bulk` — a
Phase 3 snapshot loads as-is); `seq` orders FIFO within a class.
No bundle content lives in the queue file — payload bytes live in
`dtn/payloads/<id>.bin`, and the WAL (`dtn/wal.log`) is the source of
truth the snapshot is rebuilt from (ADR-019).

## Hook script

`dtn-hook.sh <event> [--state-dir <dir>]` (default state dir
`/var/lib/ngpfi`, or `$NGPFI_STATE_DIR`). File operations only,
idempotent, safe to run by hand today. Exit 2 on an unknown event or
argument.

Hook resolution in the daemon: `NGPFI_DTN_HOOK` env → the
`--hook-script` / config value → installed
`/usr/local/lib/ngpfi/dtn-hook.sh` (put there by
`installers/install-gateway.sh`) → inline file-op fallback with a
warning. The inline fallback performs exactly the file operations in
the hook table above.

## What is NOT built here

The BPv7 wire transport (CBOR encoding, custody transfer,
fragmentation/reassembly, expiry, Reticulum/LoRa carriage of
bundles, automatic capture of failed IP traffic) is deferred per
ADR-020 — the Phase 4 daemon flushes through the sink transport
(handoff to the restored IP uplink, recorded in the delivery log).
Nothing here documents the wire transport as done.
