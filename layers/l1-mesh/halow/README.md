# L1 — HaLow

> **Status: Phase 3.** 802.11ah + BATMAN-adv config and gate-node
> advertisement are built and tested in the sim harness.

## What is rendered (per MBN node)

`ngpfi render` emits, under `etc/ngpfi/<node>/`:

- `halow.conf` — Morse Micro 802.11ah HAT, interface `halow0`:
  mesh-point mode, mesh id `ngpfi-mesh`, 915 MHz / 4 MHz / 20 dBm,
  and the node's mesh IP (`mbn-01` → `10.20.0.2/16`, `mbn-02` →
  `10.20.0.3/16`, `mbn-03` → `10.20.0.4/16` — node index + 1 on the
  mesh /16). Bring-up is standard `iw` mesh-point commands, executed
  by `mesh-up.sh`.
- `batman-adv.conf` — the real `batctl` command set (there is no
  batctl config file; this file IS the command set):
  `batctl if add halow0`, `gw_mode server|off`, `orig_interval 1000`,
  `hop_penalty 30`, `gw_sel_class 20`, `multicast_mode 1`. The
  sysfs equivalents are listed in comments. Every line is validated
  against batctl's command grammar by the adapter test
  (`tests/e2e/mesh-adapter.py`) and by `install-mbn.sh`.
- `gate-advertisement.conf` — `gate_advertise: true|false` +
  `batman_gw_mode: server|off`. Rule (ADR-014): **any MBN with an
  uplink advertises Internet reachability to the mesh** (`batctl
  gw_mode server`); without an uplink it runs `gw_mode off`. In
  `config/examples/three-node-mesh.yaml`, `mbn-01` has a DePIN uplink
  and advertises; `mbn-02` does not.
- `mesh-up.sh` — operator bring-up script (HaLow `iw` join +
  BATMAN-adv `batctl` set). Installed executable by `install-mbn.sh`,
  validated with `sh -n`, **never run by the installer** (ADR-010).

## Sim model (ADR-005)

The mesh sim (`sim/mesh-simulator/mesh_sim.py`) models the OGM
exchange: 1 s interval, 5 s purge, TQ decay per hop (hop penalty 30
on HaLow, 100 on LoRa), dedup by (originator, seqno), liveness vs
routing kept separate. Three simulated MBNs form a BATMAN-adv mesh
and stay visible to each other — asserted by
`tests/chaos/mesh-chaos.py` (Gate G3 a/c/d).

## Hardware

HaLow HAT absent on a node is a warning at install time, not a
failure: the config is installed and the §9 emulator is the test
stand-in. Real hardware swaps in by config — no code change.
