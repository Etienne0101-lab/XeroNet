# Architecture — NGP-FI

> **Status: Phase 1.** L2 generators, L3 service plane, split DNS, and
> `ngpfi apply` against real destinations are built (below). The
> failover daemon (Phase 2), mesh/overlay (Phase 3), DTN/deadmesh
> daemons (Phase 4), and controller plane (Phase 5) are not built yet;
> nothing here claims they work.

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

## Phase 1 — what was built

### L2 router generators

Artifact bodies live as templates under `layers/` and are embedded by
`ngpfi render` (ADR-009: the `layers/` file is canonical;
`cli/internal/render/templates/` is a byte-identical mirror, pinned by
test). Substitution is plain `{{PLACEHOLDER}}` replacement — no
template engine — so nftables/UCI braces pass through untouched.

- Gateway, OpenWrt (default): `openwrt-uci/network` (wan/lan/mesh/mgmt
  + optional `wlan`), `uci-defaults/50-ngpfi` (first-boot import),
  `openwrt-image/README` (Image Builder recipe),
  `nftables.rules` (default-deny; DNS open from mesh/LAN for split
  DNS), `policy-routing.conf` (marks 0x1–0x4 → tables depin/tvws/cell/
  lora; default P1 health-checked).
- Gateway, OPNsense (`render --target opnsense`): `opnsense/config.xml`
  (interfaces, default-deny WAN filter, dnsmasq domain override for
  split DNS; well-formed XML, asserted by test).
- Edge, VirtualAP: `hostapd.conf`, `dnsmasq.conf`, `split-dns.conf`,
  `nftables.rules`, `virtualap.profile` (see
  `layers/l2-router/virtualap/generate.sh` for a standalone entrypoint).
- Gateway Wi-Fi client (optional): when the gateway config declares an
  `interfaces.wlan` entry, render adds `openwrt-uci/wireless` (sta
  client, `disabled '1'`), `wpa_supplicant-wlan.conf`, the `wlan` UCI
  block, and nftables forward/masquerade via the wlan interface. No
  SSID or key is ever rendered. The interface stays down until the
  Phase 2 optimizer attaches it (ADR-012).

### L3 service plane

Fixed app table on the service plane (10.20.20.0/24), one static IP
per app so split DNS can address it by name:

| Service | Apps (IP) |
|---|---|
| Homedroid | Jellyfin .11, Immich .12, Syncthing .13 |
| Podroid | AdGuard .21, Uptime Kuma .22, Vaultwarden .23 |
| Termux | proot Debian .31 |

`ngpfi render` emits a per-service compose file / proot profile
(`services/<svc>/...`) plus a combined `docker-compose.yml`.
`.1` is the service-plane resolver/gateway. Images are upstream
defaults; pin digests before a production rollout.

### Split DNS (§6.5)

One deployment-wide `split-dns.conf` (dnsmasq drop-in, identical bytes
on gateway and edge — shared header, ADR-007): `local=/mesh.local/`,
per-app `address=` lines, wildcard `address=/mesh.local/<plane .1>`,
`server=/mesh.local/<plane .1>`. Explicit upstreams are honoured
verbatim and pinned with `no-resolv` + `strict-order`; upstream
`system` means `/etc/resolv.conf`. Local names resolve with every
uplink down — proven by `tests/e2e/split-dns-and-uplink.py`.

### Apply — real destinations (ADR-007)

`ngpfi apply` maps each artifact to its real path
(`etc/nftables.d/ngpfi.nft`, `etc/dnsmasq.d/ngpfi-split-dns.conf`,
`etc/ngpfi/uci/network`, `etc/systemd/system/*.service`,
`var/lib/ngpfi/services/...`, …) under `--root` (`/` = live system).
`--plan` / `--dry-run` preview with unified diffs and write nothing.
Apply is idempotent; a destination collision (two artifacts, one path,
different bytes) fails loudly — `apply --root` supports one gateway
and one edge node per root.

## Phase map

- Phase 0 (done): CLI, schema + validator, deterministic renderer,
  `doctor`, failover state machine, sim skeleton, CI.
- Phase 1 (done): gateway + edge installers, L2 generators, service
  plane, split DNS, `apply` to real destinations, Wi-Fi client
  interface (optimizer stub, ADR-012).
- Phase 2: failover daemon, health probes, `ngpfi uplink *` live paths,
  optimizer subsystem (NYC free mesh Wi-Fi uplink, ADR-012).
- Phase 3: HaLow/BATMAN + LoRa/Meshtastic/Reticulum, MBN installer.
- Phase 4: DTN service, deadmesh bridge + activation policy, reboot survival.
- Phase 5: controller plane, renderer service, dashboards, alerts, web UI.
- Phase 6: hardening, signed release, full doc verification.
