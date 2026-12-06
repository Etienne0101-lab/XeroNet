# L5 — DTN

> **Status: Phase 4 built.** The Bundle Protocol v7 queue service is
> real (`cli/internal/dtn`): append-only WAL + payload files +
> snapshot, crash recovery, priority classes, flush scheduler,
> Prometheus metrics. The daemon integrates it (flush on uplink-up /
> timer / marker, deadmesh lifecycle, hook calls).

## What Phase 4 implements (ADR-019/020)

- **Store** (`<state-dir>/`): `dtn/wal.log` (append-only JSON-lines,
  fsync on every record), `dtn/payloads/<id>.bin` (opaque payload, one
  file per bundle), `dtn/lock` (flock), `dtn-queue.json` (snapshot in
  the Phase 3 format extended with `priority`/`seq`),
  `dtn-deliveries.jsonl` (audit log). Enqueue order: payload →
  WAL → snapshot. Replay stops at the first torn WAL line and
  truncates it; no WAL → snapshot load (Phase 3 `{"bundles":[]}`
  loads empty; missing priority reads as `bulk`); orphan payloads
  reaped on open; compaction past 512 WAL lines. Delivery is
  at-least-once (Send, then dequeue record).
- **Priority classes:** interactive > bulk > background, strict,
  FIFO within a class by sequence (`b-%06d`). Flush stops at the
  first transport error.
- **Scheduler:** flush on uplink-up (immediate, in the daemon), on a
  60 s timer (only while active ≠ P4), or on a manual `dtn flush` /
  the `dtn-flush-requested` marker.
- **CLI:** `ngpfi dtn queue [--json]`, `ngpfi dtn enqueue
  --destination … --priority … (--payload … | --payload-file …)`,
  `ngpfi dtn flush`, `ngpfi dtn serve` (`dtn --daemon` alias;
  never auto-flushes without a `failover-state.json`).
- **Metrics:** `dtn_queue_depth{class}`,
  `dtn_oldest_bundle_age_seconds`, `dtn_bundles_enqueued_total`,
  `dtn_bundles_flushed_total` (derived at scrape time) on the
  daemon's `GET /metrics` (loopback, default `127.0.0.1:9100`).

## BPv7 subset (ADR-020)

Implemented: bundle model, persistent queue, priority scheduling,
flush ordering, delivery log, metrics. Deferred, never claimed as
done: CBOR wire encoding, custody transfer,
fragmentation/reassembly, bundle expiry, Reticulum/LoRa carriage,
automatic capture of failed IP traffic. `Transport` +
`SinkTransport` (records the handoff to the restored IP uplink) is
the seam the wire transport plugs into. No payload format is
invented: a bundle is opaque bytes + destination + priority class.

## Hook contract (see `hooks.md`)

- Hook table: `p4-enter` → enable-queue, `uplink-up` →
  flush-queue, `p4-leave` → disable-queue.
- Queue file: `<state-dir>/dtn-queue.json`,
  `{bundles: [{id, destination, bytes, queued_at, priority, seq}]}`
  — validated by `cli/internal/overlay.ValidateDTNQueue`
  (priority must be a known class; ids unique).
- Hook script: `dtn-hook.sh <event> [--state-dir <dir>]` — file
  operations only, idempotent. The daemon calls it on transitions
  (resolution: `NGPFI_DTN_HOOK` → `/usr/local/lib/ngpfi/dtn-hook.sh`
  → inline file-op fallback with a warning). Installed by
  `installers/install-gateway.sh` to `/usr/local/lib/ngpfi/`.
- The `dtn-enabled` marker is owned by the failover daemon (P4
  entry); the flush marker `dtn-flush-requested` is what the daemon
  honors on `uplink-up`.

## Operating notes

- `dtn enqueue` outside P4 is allowed by design (operator/test
  path): the queue fills while the uplink is down and drains when it
  returns.
- Queue survival is tested for real: `tests/chaos/dtn-reboot.py`
  kills the daemon with SIGKILL mid-queue and verifies every bundle
  is still queued after restart (evidence artifact
  `tests/chaos/dtn-reboot-<timestamp>.md`).
- `dtn-queue.service` runs `ngpfi dtn serve`. It is installed but
  NOT enabled (ADR-010) — the failover daemon owns the flush
  scheduling; enable the unit by hand only on a node that runs no
  failover daemon.
