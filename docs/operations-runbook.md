# Operations Runbook — NGP-FI

> **Status: Phase 0 scope stub.** Runbooks land with the phase that builds
> the capability they cover. The failover procedure below describes the
> implemented state machine; the live daemon procedures arrive in Phase 2.

## Uplink failover (state machine implemented, daemon Phase 2)

- Tiers (strict priority): P1 DePIN → P2 TVWS/satellite → P3 Cellular →
  P4 deadmesh/LoRa.
- DOWN after 3 consecutive probe failures (30 s interval); recovery
  preempts only after 5 consecutive healthy probes.
- Entering P4 enables the DTN queue automatically.
- Manual override: `ngpfi uplink failover <tier>` — expires after 1 h
  unless `--sticky`. Check state: `ngpfi uplink status --json`.

## Gateway failover (Phase 5)

- VRRP/keepalived standby promotion (target: within 10 s). Procedure
  lands with the `gateway-ha` topology.

## Battery swelling response (Phase 1)

- Phone edge nodes: use bypass charging where supported; otherwise ACCA
  (pause 75 % / resume 70 %) or a smart-plug 60–80 % charge window.
- **If a battery swells: power off, do not charge or puncture, place on a
  hard non-flammable surface outdoors, and replace the device.** Do not
  continue operating a swollen node.

## Spectrum interference response (Phase 3)

- HaLow/LoRa channel planning; directional antennas; fall back to the LoRa
  mesh. Procedure lands with the mesh installers.

## Recovery

- Config drift: `ngpfi validate` + `ngpfi render` + `ngpfi apply`
  (idempotent).
- DTN queue survives reboot (Phase 4); check with `ngpfi dtn queue`.
- Logs: `ngpfi logs [--layer L]`; structured logs land with the daemons.
