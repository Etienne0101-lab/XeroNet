# Architecture — NGP-FI

> **Status: Phase 0 scope stub.** This document states the architecture as
> specified in NGP-FI-WP-001 v1.0. Layer content lands with the phase that
> builds it; nothing here claims an unbuilt component works.

## Layer model (binding, §3)

```mermaid
flowchart TD
    L6[L6 ORCHESTRATION — role assignment · health · failover · config render]
    L5[L5 OVERLAY/SEC — Reticulum · WireGuard · ZeroTier · DTN]
    L4[L4 UPLINK PLANE — P1 DePIN → P2 TVWS/SAT → P3 Cellular → P4 deadmesh/LoRa]
    L3[L3 SERVICE PLANE — Homedroid · Podroid · Termux]
    L2[L2 ROUTER/CTRL — VirtualAP · OpenWrt · OPNsense]
    L1[L1 MESH/RADIO — HaLow+BATMAN-adv · LoRa+Meshtastic+Reticulum · Wi-Fi AP]
    L0[L0 SUBSTRATE — Phones · PCs · radios · power]
    L6 --> L5 --> L4 --> L3 --> L2 --> L1 --> L0
```

## Node roles

| Role | ID prefix | Function |
|---|---|---|
| Edge Node | `en-*` | Wi-Fi AP + local services + split DNS |
| Mesh Backbone Node | `mbn-*` | HaLow/BATMAN relay + LoRa relay |
| Gateway Node | `gn-*` | Internet egress, policy routing, DTN, deadmesh |
| Controller Node | `cn-*` | Inventory, orchestration, observability |

Roles are composable (collapsed mode for Phase 0 single-device testing);
separation is the default. See `config/schema/ngpfi.schema.json`.

## Uplink failover state machine (§6.2)

```mermaid
stateDiagram-v2
    [*] --> P1 : start
    P1 --> P2 : 3 probe failures
    P2 --> P3 : 3 probe failures
    P3 --> P4 : 3 probe failures
    P4 --> P3 : 5 good probes
    P3 --> P2 : 5 good probes
    P2 --> P1 : 5 good probes
    P1 --> P1 : manual override / tick expiry
    P4 --> P4 : DTN queue enabled while on P4
```

Rules: R1 probe every 30 s (ICMP ×2 anchors + HTTP 204 + DNS) · R2 DOWN
after 3 failures · R3 strict priority · R4 5-probe hysteresis before
preemption · R5 DTN auto-enabled on P4 · R6 structured event + counter per
transition · R7 manual override expires after 1 h unless `--sticky` ·
R8 pure function `(state, event) -> (state, actions)`.
Implementation: `cli/internal/failover/` (Phase 0, tested exhaustively).

## Data flow

```
CLIENT (Wi-Fi)
   │
   ▼
EDGE NODE — VirtualAP/OpenWrt
   ├──[split DNS]──► LOCAL SERVICE PLANE (Homedroid / Podroid / Termux)
   ├──[mesh dst]───► HaLow / BATMAN-adv ──► Reticulum overlay
   └──[inet dst]───► GATEWAY NODE policy router
                        ├─ P1 DePIN gateway
                        ├─ P2 TVWS / satellite / fiber
                        ├─ P3 Cellular
                        └─ P4 deadmesh → LoRa → Internet
                                   │
                              DTN queue (parallel)
```

## Addressing (§14)

| Segment | Subnet | Purpose |
|---|---|---|
| Mesh L2 | 10.20.0.0/16 | BATMAN-adv mesh |
| Client pool | 10.20.10.0/24 | DHCP clients on EN |
| Service plane | 10.20.20.0/24 | Homedroid/Podroid |
| Gateway mgmt | 10.20.99.0/24 | MGMT VLAN |

## Phase map

- Phase 0 (this): CLI, schema + validator, deterministic renderer,
  `doctor`, failover state machine, sim skeleton, CI.
- Phase 1: gateway + edge installers, L2 generators, service plane, split DNS.
- Phase 2: failover daemon, health probes, `ngpfi uplink *` live paths.
- Phase 3: HaLow/BATMAN + LoRa/Meshtastic/Reticulum, MBN installer.
- Phase 4: DTN service, deadmesh bridge + activation policy, reboot survival.
- Phase 5: controller plane, renderer service, dashboards, alerts, web UI.
- Phase 6: hardening, signed release, full doc verification.
