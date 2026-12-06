# Operations Runbook — NGP-FI

> **Status: Phase 2.** The failover daemon and optimizer procedures
> below are built. Gateway failover (Phase 5) and DTN/deadmesh
> procedures (Phase 4) land with their phases.

## Uplink failover daemon (built, Phase 2)

- Tiers (strict priority): P1 DePIN → P2 TVWS/satellite → P3 Cellular → P4 deadmesh/LoRa.
- P1 has two sources: DePIN (default) and NYC free mesh Wi-Fi (optimizer, ADR-012). The Wi-Fi source wins P1 when its score beats the DePIN reference (70) or DePIN is down; a source switch inside P1 is logged (`p1-source-changed`) but is not a failover transition.
- DOWN after 3 consecutive probe failures (30 s interval); recovery preempts only after 5 consecutive healthy probes.
- Entering P4 enables the DTN queue automatically (marker file `<state-dir>/dtn-enabled` + `dtn_enabled` in probe-state.json; the DTN daemon itself lands in Phase 4).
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
- DTN queue survives reboot (Phase 4); check with `ngpfi dtn queue`.
- Logs: `ngpfi logs [--layer L]`; follow with `ngpfi logs -f`.
