# Chaos tests — NGP-FI

> **Status: Phase 4 — built and gated.** Chaos tests drive the REAL
> `ngpfi daemon` (sim prober + sim routing, 1 s probe interval)
> against the REAL fault injector, and the REAL mesh sim for mesh
> chaos. No `t.Skip` anywhere in this repo for security or chaos
> tests, per spec §11. A missing chaos test is a missing gate, not
> a passed one.

Run: `make chaos` (fast tests, ~2-3 minutes) or `make soak` (30-minute
soak, ~31 minutes wall-clock — do not shorten it).

## Harness

`chaos_lib.py` — `ChaosEnv`: starts the injector (ephemeral port) +
the daemon against `config/examples/nyc-wifi-gateway.yaml`, polls the
daemon's state files (`probe-state.json`, `optimizer-state.json`,
`routing-model.json`, `ngpfi.log`, `dtn-enabled`, `dtn-queue.json`,
`dtn-deliveries.jsonl`, `deadmesh-state.json`, `/metrics`), and
provides `wait_for` / `wait_active` with deadlines. Every check prints
`[PASS]`/`[FAIL]` with its detail; the script exits 0 only when all
checks pass. Phase 4 additions: ephemeral `/metrics` and deadmesh
ports (never the 9100/1080 defaults), `extra_env` for the daemon
(e.g. `NGPFI_DTN_HOOK`), `kill9_daemon()` / `restart_daemon()`
(hard-reboot simulation), and `dtn_queue()` / `deliveries()` /
`metrics_text()` / `deadmesh_state()` / `tcp_connectable()`.

## Cases

1. `chaos/uplink-cascade` (`tests/chaos/uplink-cascade.py`, Gate G2 a)
   — kill P1, P2, P3 in sequence; assert P1→P2→P3→P4 within R2 timings
   (3 failed probes, ~3 s each), DTN auto-enable on P4 (R5, marker
   file + state), then recovery in reverse with R4 hysteresis (4 good
   probes must NOT preempt; the 5th does, ~5 s), exactly 6
   transitions, 6 `switch-to` events in `ngpfi.log`, zero unforced
   transitions in 5 s of steady state. Note: killing DePIN alone does
   NOT switch tiers while P1 rides Wi-Fi — that is the test's first
   assertion.
2. `nyc-wifi` (`tests/chaos/nyc-wifi.py`, Gate G2 b) — failover
   TO and FROM the NYC Wi-Fi uplink; portal-present-but-
   unauthenticated (assert NO traffic routes through it: optimizer
   selects nothing, LinkNYC never attached, routing stays on eth0);
   portal-cleared via `ngpfi optimizer portal-clear` (traffic flows
   via wlan0); score-driven P1 source switching (degraded Wi-Fi falls
   back to DePIN below score 70; restored Wi-Fi wins P1 back).
3. `chaos/soak` (`tests/chaos/soak.py`, Gate G2 c) — the full
   30-minute soak under steady faults (DePIN down + all Wi-Fi down,
   P2/P3/P4 up): exactly 1 transition (P1→P2 at the start), zero
   unforced transitions, daemon alive throughout. Evidence is
   committed as `tests/chaos/soak-<timestamp>.md` (polls, transition
   table, verdict); the raw poll log `soak-<timestamp>.log` is
   gitignored.
4. `chaos/mesh-chaos` (`tests/chaos/mesh-chaos.py`, Gate G3 a/c/d) —
   drives the REAL mesh sim (`sim/mesh-simulator/mesh_sim.py`) plus
   the real `ngpfi mesh peers` CLI against
   `config/examples/three-node-mesh.yaml`: (a) three MBNs form a
   BATMAN-adv mesh — the observer (mbn-01) sees mbn-02 + mbn-03, all
   HaLow TQ 255 direct, and mbn-01 sees the gateway advertisement via
   mbn-02's table; (c) kill mbn-03 mid-test — `ngpfi mesh peers`
   converges (removed node gone, remaining mesh connected,
   convergence ≤ 15 s), then rejoin heals; (d) node-kill as its own
   check, and radio-loss — drop the mbn-01↔mbn-02 HaLow link, the peer
   stays visible via LoRa (TQ < 255, hops 0), restore it and the peer
   returns to HaLow TQ 255.
5. `chaos/ha-promotion` (`tests/chaos/ha-promotion.py`, ADR-016) —
   renders + structurally validates `keepalived.conf` for both
   gateways, kills MASTER, measures the promotion wall-clock and
   prints `[MEASURED]` against the 10 s G5 target (reported honestly,
   not claimed here — G5 re-verifies in Phase 5), asserts promotion
   is bounded (< 30 s), then preempt on MASTER return.
6. `chaos/dtn-deadmesh` (`tests/chaos/dtn-deadmesh.py`, Gate G4) —
   DTN queue + deadmesh bridge against the real daemon and the real
   DTN hook script: deadmesh inactive on P1 (no state, nothing
   listening); three bundles enqueued by hand; all uplinks down →
   P4 (marker + bridge active on its ephemeral port, SOCKS5 greeting
   answered, a real CONNECT relays an HTTP request to the injector);
   one more bundle enqueued on P4; /metrics depth by class; uplinks
   restored → P1, queue flushes in priority order (interactive FIFO,
   then bulk, then background), bridge drained and stopped, marker
   gone, `flushed_total 4`.
7. `chaos/dtn-reboot` (`tests/chaos/dtn-reboot.py`, Gate G4) —
   reboot survival for real: three bundles enqueued, daemon killed
   with SIGKILL (no cleanup), queue verified intact from disk alone
   (ids/priorities/seq + payload files), daemon restarted against
   the same state dir (WAL replay, recovered depth), `dtn flush`
   delivers all three in priority order. Evidence is committed as
   `tests/chaos/dtn-reboot-<timestamp>.md`.

## Planned (later phases)
