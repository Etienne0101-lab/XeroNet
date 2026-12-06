# Operations Runbook — NGP-FI

> **Status: Phase 4.** The failover daemon, optimizer, DTN queue +
> deadmesh procedures below are built. Gateway failover (Phase 5)
> lands with its phase.

## Uplink failover daemon (built, Phase 2)

- Tiers (strict priority): P1 DePIN → P2 TVWS/satellite → P3 Cellular → P4 deadmesh/LoRa.
- P1 has two sources: DePIN (default) and NYC free mesh Wi-Fi (optimizer, ADR-012). The Wi-Fi source wins P1 when its score beats the DePIN reference (70) or DePIN is down; a source switch inside P1 is logged (`p1-source-changed`) but is not a failover transition.
- DOWN after 3 consecutive probe failures (30 s interval); recovery preempts only after 5 consecutive healthy probes.
- Entering P4 enables the DTN queue automatically (marker file `<state-dir>/dtn-enabled` + `dtn_enabled` in probe-state.json), starts the deadmesh SOCKS5 bridge, and runs the `p4-enter` hook. Leaving P4 runs the `uplink-up` hook, flushes the queue immediately, runs the `p4-leave` hook, and drains/stops the bridge. See "DTN queue + deadmesh (built, Phase 4)" below.
- Manual override: `ngpfi uplink failover <tier>` — expires after 1 h unless `--sticky`. The daemon picks it up within one probe interval. Check state: `ngpfi uplink status --json`.
- Start/stop: `systemctl enable --now ngpfi-health-probe.service` / `systemctl stop ngpfi-health-probe.service`. Foreground test run: `ngpfi daemon --prober sim --routing sim --probe-interval 1 --fault-injector http://127.0.0.1:8901`.
- Logs: `ngpfi logs [--layer l4-uplink]`; follow with `ngpfi logs -f`. Every transition is a structured `switch-to` event in `ngpfi.log`.
- If the daemon dies: the last routing state persists (the kernel keeps the last default route). Restart the daemon; it reconciles routing with the loaded state at startup. If it cannot start, check `ngpfi daemon` stderr: missing ping/curl/dig (real prober) is the usual cause.

## NYC Wi-Fi optimizer (built, Phase 2 — ADR-012)

- Check the decision: `ngpfi optimizer status` (or `--json`). Candidates, scores, eligibility reasons, selected network, and any portal action are all there.
- A network with a captive portal never carries traffic. Complete the auth yourself, then `ngpfi optimizer portal-clear <network-id>`. The daemon re-verifies with an HTTP 204 check on the next cycle.
- If a network scores well but is never selected, read its `reason` in `optimizer status --json` (portal present / signal < -85 dBm / bandwidth < 256 kbps / network down).
- If P1's source flaps between DePIN and Wi-Fi, the network is marginal at the 70 threshold — remove it from the secret file or take it down until it is stable. Source switches are not failover transitions, but a marginal source is not a reliable P1.
- Legal: client use per each network's terms only; no resale; no bypassing portals; no one else's credentials. See `docs/legal-compliance.md`.

## DTN queue + deadmesh (built, Phase 4 — ADR-019/020/021/022)

- Check the queue: `ngpfi dtn queue` (or `--json`). Depth per class,
  oldest bundle age, bundle list. A missing store reads as an empty
  queue; a corrupt snapshot with no WAL is exit 1.
- Enqueue by hand (operator/test path; also allowed outside P4):
  `ngpfi dtn enqueue --destination <dtn-uri> --priority
  interactive|bulk|background --payload <bytes>` or `--payload-file
  <path>`. Priority defaults to `bulk`.
- Flush by hand: `ngpfi dtn flush` — delivers in priority order
  (interactive first, FIFO within a class) through the sink transport
  (handoff to the restored IP uplink, recorded in
  `dtn-deliveries.jsonl`). It stops at the first transport error;
  bundles already sent stay delivered, the rest stay queued.
- The daemon flushes automatically: immediately on uplink-up, on a
  60 s timer (only while active ≠ P4), or when the
  `dtn-flush-requested` marker appears. It never flushes on P4.
- Standalone flush scheduler (a node with no failover daemon):
  `ngpfi dtn serve` (or `dtn --daemon`). It never auto-flushes
  without a `failover-state.json`; manual `dtn flush` still works.
- Queue survival: the queue survives a hard reboot — WAL + payload
  files + snapshot, fsync on every record. A torn WAL tail (kill -9
  mid-write) is truncated on open; the two good bundles before it
  are recovered. Proven by `tests/chaos/dtn-reboot.py` (evidence
  artifact `tests/chaos/dtn-reboot-<timestamp>.md`).
- Deadmesh bridge: active only on P4. Check with `ngpfi deadmesh
  status`. It refuses to start outside P4 (exit 3) — `deadmesh
  serve` and `uplink failover p4 --activate-deadmesh` both enforce
  it. The daemon starts it on P4 entry and drains (5 s) + stops it
  on recovery. Listen address defaults to `127.0.0.1:1080`
  (loopback only). Never enable `deadmesh.service` by hand on a
  node that runs the failover daemon.
- Metrics: `curl http://127.0.0.1:9100/metrics` (loopback; the
  actual address is in `<state-dir>/metrics-addr` when an ephemeral
  port is used). Gauges `dtn_queue_depth{class}` and
  `dtn_oldest_bundle_age_seconds`; counters
  `dtn_bundles_enqueued_total` / `dtn_bundles_flushed_total`.
  Disable with `--metrics-addr ""` / `NGPFI_METRICS_ADDR=""`.
- Hook script: the daemon calls `dtn-hook.sh <event>` on
  transitions (`NGPFI_DTN_HOOK` → `/usr/local/lib/ngpfi/dtn-hook.sh`
  → inline file-op fallback with a warning). A hook failure is
  logged, never fatal.
- BPv7 scope (ADR-020): the queue, scheduling, delivery log, and
  metrics are built. CBOR wire encoding, custody transfer,
  fragmentation/reassembly, expiry, Reticulum/LoRa carriage, and
  automatic capture of failed IP traffic are NOT built — do not
  promise them to an operator.

## Gateway failover (Phase 5)

- VRRP/keepalived standby promotion (target: within 10 s). Procedure
  lands with the `gateway-ha` topology.

## Battery swelling response (Phase 1)

- Phone edge nodes: use bypass charging where supported; otherwise ACCA
  (pause 75 % / resume 70 %) or a smart-plug 60–80 % charge window.
- **If a battery swells: power off, do not charge or puncture, place on a
  hard non-flammable surface outdoors, and replace the device.** Do not
  continue operating a swollen node.

## Spectrum interference response (Phase 3 — built)

- HaLow/LoRa channel planning; directional antennas; fall back to the LoRa
  mesh. The LoRa fallback is automatic at the mesh layer: a HaLow drop
  keeps the peer visible over LoRa (proven by
  `tests/chaos/mesh-chaos.py`, Gate G3 d). Channel planning is an
  operator procedure — see `layers/l1-mesh/README.md`.

## Recovery

- Config drift: `ngpfi validate` + `ngpfi render` + `ngpfi apply`
  (idempotent).
- DTN queue survives reboot (Phase 4, proven by
  `tests/chaos/dtn-reboot.py`); check with `ngpfi dtn queue`.
- Logs: `ngpfi logs [--layer L]`; follow with `ngpfi logs -f`.
