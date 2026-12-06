# L5 — DTN

> **Status: Phase 3 hooks only.** Bundle Protocol v7 queue service +
> sync scheduler are Phase 4. This layer documents the hook contract
> the Phase 4 daemon will use — nothing here is a daemon, and nothing
> here is documented as done.

See `hooks.md` for the full contract. Summary:

- Hook table: `p4-enter` → enable-queue, `uplink-up` →
  flush-queue, `p4-leave` → disable-queue.
- Queue file: `<state-dir>/dtn-queue.json`,
  `{bundles: [{id, destination, bytes, queued_at}]}` — validated by
  `cli/internal/overlay.ValidateDTNQueue`.
- Hook script: `dtn-hook.sh <event> [--state-dir <dir>]` — file
  operations only, idempotent, safe to run by hand today. Exit 2 on
  an unknown event.
- The `dtn-enabled` marker is owned by the Phase 2 failover daemon
  (P4 entry); the flush marker `dtn-flush-requested` is what the
  Phase 4 daemon will honor on `uplink-up`, draining the queue
  through `ngpfi dtn flush`.

The DTN daemon (bundle store, store-and-forward scheduling, LoRa
transport of bundles, expiry) is Phase 4 work.
