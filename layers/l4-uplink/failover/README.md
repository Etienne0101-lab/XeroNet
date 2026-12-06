# L4 — Failover

> **Status: Phase 2 built.** Pure-function state machine (cli/internal/failover) + health-probe daemon (cli/internal/daemon) + probers (cli/internal/prober) + routing drivers (cli/internal/routing). The state machine itself was implemented in Phase 0 and is unchanged in Phase 2 (exhaustive 4,212-pair test still green).

- Daemon: `ngpfi daemon` — one loop around `failover.Transition`; probes every tier every 30 s (ICMP x2 + HTTP 204 + DNS, healthy at >= 2 of 4), performs the returned actions (routing switch, DTN flag, structured event log), persists state under the state dir.
- DTN enable signal (R5): marker file `<state-dir>/dtn-enabled`, present exactly while on P4. The Phase 4 DTN daemon watches it.
- P1 has two sources (ADR-012): DePIN and NYC free mesh Wi-Fi (optimizer). A P1 source switch is logged, not a failover transition.
- See ADR-013 for the daemon/prober/routing design and its honest limits (no packet marking in nftables yet; P4 has no IP default route; ICMP blocked in this sandbox).
