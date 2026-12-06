# Operations Runbook — NGP-FI

> **Status: Phase 6.** The failover daemon, optimizer, DTN queue +
> deadmesh, gateway HA, and controller plane procedures below are
> built. The services/logs/doctor API rows are read-only and live
> (ADR-032); token auth is built (ADR-031); the alert webhook
> accepts a bearer token (ADR-033).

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

## Gateway failover (built, Phase 5 — ADR-025)

- VRRP/keepalived standby promotion within 10 s (hard gate, measured
  3.67–3.68 s by the sim on the rendered `keepalived.conf`).
- Procedure: kill the MASTER (`systemctl stop ngpfi-keepalived` on
  gn-01, or power it off) → watch the `HAPromotion` alert fire
  (info) and `ngpfi_ha_master` move to gn-02
  (`curl <metrics-addr>/metrics | grep ngpfi_ha_master`, or the
  "NGP-FI uplink state" Grafana dashboard) → gn-01 returns and
  preempts (higher priority 100 retakes the VIP; watch
  `HAPromotion` fire again and `ha-state.json` on gn-01 say
  MASTER).
- `ha-state.json` lives in the state dir on each gateway (written
  by `ngpfi-ha-notify` on every keepalived transition); a stale
  file means keepalived has not transitioned since the daemon
  started — check `keepalived -t -f /etc/keepalived/keepalived.conf`
  and the VRRP multicast nftables rule (`ip protocol 112 accept`
  on mesh) before assuming the election is broken.
- Sandbox honesty: the 10 s number is proven by the sim measurement
  on the rendered conf + `keepalived -t` validation. It is NOT a
  proof of real multicast election, real VIP takeover on an
  interface, real `notify_*` execution under keepalived, or
  keepalived's behaviour under packet loss — those need real
  hardware, and Phase 6 did no real-hardware work: validation is
  outstanding (see "Remaining validation" in the final report).

## Controller plane (built, Phase 5 — ADR-023/026/029)

- Daily check: `ngpfi controller health` (exit 0 ok / 4 degraded),
  `GET /api/v1/alerts` (or the web UI Alerts section), and the
  Grafana "NGP-FI uplink state" dashboard. A degraded overall with
  a remote node `unreachable` means no mesh evidence for that node
  — expected, not a failure: no agent protocol exists, and the
  controller only knows a remote node from mesh peers (ADR-029).
- Alert triage — what each alert means, what to check first, when
  it clears:
  - `GatewayDown` (critical, Prometheus-only): the controller's
    Prometheus has not scraped a gateway (`up{job="ngpfi-gateway"}
    == 0`). Check the gateway is up, the daemon is running, and
    `--metrics-addr <mgmt-ip>:9100` + the 9100/tcp nftables rule
    are in place. It NEVER fires from the daemon — if you only
    watch `alerts.json`, you will never see it; check Prometheus.
  - `UplinkTierDown` (warning, 90 s): one tier unhealthy for 90 s.
    Check `ngpfi uplink status` for that tier's latency/fail
    count, then the tier itself (DePIN gateway, TVWS link,
    cellular modem). Clears when the tier is healthy again.
  - `AllUplinksDown` (critical, 90 s): no tier healthy. The
    gateway is on P4 (DTN + deadmesh). Check every tier, then the
    DTN queue depth (`ngpfi dtn queue`) — bundles queue until an
    uplink returns. Clears on recovery; the daemon flushes the
    queue on uplink-up.
  - `DTNBacklogHigh` (warning, 5 m, >100 bundles): the queue is
    growing faster than it drains. Check the uplink is really up
    and the flush timer is running; flush by hand
    (`ngpfi dtn flush`) if the timer is stuck.
  - `DTNOldestBundleStale` (warning, 5 m, oldest >3600 s): a
    bundle has waited over an hour. Check the same as
    `DTNBacklogHigh`; a single stuck bundle blocks nothing (flush
    stops at the first transport error — read
    `dtn-deliveries.jsonl` for the failing destination).
  - `DeadmeshActiveWhileUplinkUp` (critical, 5 m): the bridge is
    up while a tier is healthy — a policy violation. Stop the
    bridge (`ngpfi deadmesh status`, then stop the unit) and check
    why it started outside P4; the daemon starts it only on P4.
  - `HAPromotion` (info, 0 s): a VRRP promotion happened. See
    "Gateway failover" above — expected on MASTER loss and on
    MASTER return (preempt).
  - `OptimizerNoCandidates` (warning, 10 m): no eligible NYC
    Wi-Fi candidate for 10 m. Check `ngpfi optimizer status` —
    portal present, signal, or bandwidth is the usual cause (see
    the optimizer procedure above).
- `GatewayDown` only fires in Prometheus, never from the daemon
  (`alerts.json` / `ngpfi.log` / webhook). Say so plainly to
  anyone watching only the daemon: a silent gateway is invisible
  to the daemon's evaluator by design.
- DTN backlog procedure: see "DTN queue + deadmesh" above.
- Optimizer portal procedure: see "NYC Wi-Fi optimizer" above.
- Webhook (optional): set `NGPFI_ALERT_WEBHOOK=<url>` on the
  controller daemon; it POSTs `alerts.json` only when the firing
  set changes. Authentication: set `NGPFI_ALERT_WEBHOOK_TOKEN`
  and it is sent as an `Authorization: Bearer <token>` header
  (ADR-033); the token value and the URL are never logged. No
  retries. Do not put a secret token in the webhook URL itself —
  use the header.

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
