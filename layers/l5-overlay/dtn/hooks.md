# DTN hooks — Phase 3 (hooks only; the daemon lands in Phase 4)

The DTN daemon itself is Phase 4 work. What Phase 3 delivers is the
clean hook contract so the daemon slots in without touching the
failover daemon, the CLI, or the overlay config: a hook table, a
queue file format, and a hook script (`dtn-hook.sh`) the daemon will
call on uplink transitions.

## Hook table

| Event | Hook | Effect |
|---|---|---|
| `p4-enter` | enable-queue | Ensure `<state-dir>/dtn-queue.json` exists (empty if new). The daemon starts queueing bundles that cannot be delivered over P1–P3. |
| `uplink-up` | flush-queue | Drop a `<state-dir>/dtn-flush-requested` marker. The daemon drains the queue through `ngpfi dtn flush` (the CLI command already exists — see the Phase 2 `dtn` command family). |
| `p4-leave` | disable-queue | Remove the flush marker. Bundles stay queued for the next P4 entry — nothing is dropped on leaving deadmesh. |

Events come from the failover daemon's tier transitions (Phase 2):
P4 is entered when P1–P3 are all DOWN (the daemon writes the
`dtn-enabled` marker), and left when any of P1–P3 recovers
(`uplink-up`).

## Queue file format

`dtn-queue.json` (validated by `cli/internal/overlay.ValidateDTNQueue`):

```json
{"bundles": [{"id": "b-0001", "destination": "mbn-02", "bytes": 2048, "queued_at": "2026-12-05T22:00:00Z"}]}
```

`id` is unique within the queue; `destination` is a node id or a
Reticulum destination hash; `bytes` is the bundle size; `queued_at`
is RFC 3339. No bundle content lives in the queue file — bundles are
payloads the daemon holds separately.

## Hook script

`dtn-hook.sh <event> [--state-dir <dir>]` (default state dir
`/var/lib/ngpfi`, or `$NGPFI_STATE_DIR`). File operations only,
idempotent, safe to run by hand today. Exit 2 on an unknown event or
argument.

## What is NOT built here

The DTN daemon (bundle store, store-and-forward scheduling, LoRa
transport of bundles, expiry, the `ngpfi dtn` queue/flush commands'
backend) is Phase 4. Nothing in Phase 3 documents it as done.
