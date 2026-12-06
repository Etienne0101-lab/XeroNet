# Architecture — NGP-FI

> **Status: Phase 3.** The failover daemon, health probes, policy
> routing drivers, the NYC Wi-Fi optimizer, and the mesh/overlay are
> built (below). The DTN/deadmesh daemons (Phase 4) and controller
> plane (Phase 5) are not built yet; nothing here claims they work.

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
Phase 2 adds the daemon that drives it (`cli/internal/daemon`) and the
optimizer that picks P1's source (`cli/internal/optimizer`): P1 is
carried by DePIN by default and by an eligible NYC Wi-Fi network when
its score beats the DePIN reference (70) or DePIN is down. A P1 source
switch is not a tier transition.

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

## Phase 2 — what was built

### Failover daemon (ADR-013)

`ngpfi daemon` (systemd unit `ngpfi-health-probe.service`,
`ExecStart=/usr/local/bin/ngpfi daemon`) is a thin loop around the
pure Phase 0 state machine: reload persisted state → optimizer pass →
probe every tier → feed results into `failover.Transition` → perform
the returned actions → persist state. It is the only place side
effects happen; the machine itself still does no I/O (ADR-004).

- **Probers** (`cli/internal/prober`): Real — ICMP to 1.1.1.1 +
  8.8.8.8 (`ping`), HTTP 204 (`curl`), DNS resolve (`dig`); a tier is
  healthy at >= 2 of 4. Sim — fault-injector HTTP API (the sim/chaos
  backend). A probe error counts as a failed probe. The daemon fails
  fast at startup when the real prober's tools are missing. In this
  sandbox ICMP is blocked (raw sockets: Operation not permitted), so
  the real prober cannot run here — the sim prober is the gate
  evidence path, per ADR-005.
- **Routing drivers** (`cli/internal/routing`): IP — static fwmark ->
  table rules installed once (idempotent), then `ip route replace
  default` in the main table AND the active tier's table on every
  switch (gateway learned from the interface's own default route;
  dev-only when there is none). Model — writes routing-model.json
  (sim/sandbox evidence). The rendered nftables ruleset does not mark
  packets, so the fwmark rules alone do not move traffic — the
  default-route switch is what moves it. P4 has no IP default route:
  it is a SOCKS5 bridge + DTN queue (Phase 4).
- **State files** (state dir, default `~/.local/state/ngpfi`):
  `failover-state.json` (machine state, also written by `uplink
  failover`), `probe-state.json` (per-tier health/latency, active
  path, P1 source, transitions, override), `optimizer-state.json`
  (candidates, scores, selection, portal action — the Phase 5
  dashboards/alerts hook), `portal-attestations.json` (operator
  portal clearances, CLI-written), `routing-model.json` (sim driver),
  `dtn-enabled` (marker file, present exactly while on P4 — R5),
  `ngpfi.log` (structured JSON events; `ngpfi logs [-f]` reads it).
- **Timings proven by chaos tests** (`tests/chaos/`): down after 3
  failed probes (~3 s at the 1 s test interval), recovery preempts
  after 5 good probes (~5 s), 4 good probes never preempt, zero
  unforced transitions in a 30-minute soak under steady faults.

### NYC free mesh Wi-Fi optimizer (ADR-012, decided)

NYC free mesh Wi-Fi is a **P1-class source alongside DePIN**
(`cli/internal/optimizer`). The state machine keeps its four tiers;
P1 is Up when DePIN is up OR an optimizer-selected Wi-Fi network is
up and eligible.

- **Discovery/attach:** `iw dev <iface> scan` + `wpa_cli` on a real
  gateway (network blocks live in the operator's secret file; the
  scanner never handles credentials); sim scanner against the fault
  injector's `/wifi` endpoints in the harness. Edge Nodes with a
  Wi-Fi client interface reuse the same scanner interface.
- **Scoring (pure function, 0–100):** signal 30, latency 25, loss 15,
  usable bandwidth 30. Eligibility floors: portal not present,
  signal >= -85 dBm, bandwidth >= 256 kbps, network up. A candidate
  wins the P1 path when its score beats the DePIN reference (**70**),
  or whenever DePIN is Down. A P1 source switch is logged
  (`p1-source-changed`) but is NOT a failover transition.
- **Captive portals:** detected by an HTTP 204 check (204 = none;
  anything else = portal). A portal-present network scores 0, is
  never selected, never attached, and never carries traffic. The auth
  step is surfaced via `ngpfi optimizer status` and the
  `portal_action_required` field in optimizer-state.json.
  `ngpfi optimizer portal-clear <id>` records the operator's
  clearance (sim: clears the modelled portal; real: attestation +
  daemon re-verification). Automated re-auth only with
  operator-supplied credentials via a secret file, and only where the
  network's terms permit — see `docs/legal-compliance.md`.
- **Sim harness:** fault-injector `/wifi` endpoints (nycmesh-1234,
  LinkNYC with a portal that starts present, nycmesh-9876;
  up/down/degrade/portal/attach), emulator profiles `nycmesh-wifi`
  and `linknyc`, topology `sim/topology/nyc-wifi.yml` (the real daemon
  against the injector).

### Apply — real destinations (ADR-007)

`ngpfi apply` maps each artifact to its real path
(`etc/nftables.d/ngpfi.nft`, `etc/dnsmasq.d/ngpfi-split-dns.conf`,
`etc/ngpfi/uci/network`, `etc/systemd/system/*.service`,
`var/lib/ngpfi/services/...`, …) under `--root` (`/` = live system).
`--plan` / `--dry-run` preview with unified diffs and write nothing.
Apply is idempotent; a destination collision (two artifacts, one path,
different bytes) fails loudly — `apply --root` supports one gateway
and one edge node per root.

## Phase 3 — what was built

### L1 mesh (ADR-014)

- HaLow + BATMAN-adv as real configs: `halow.conf` (`iw` mesh-point
  join, per-node mesh IP — mbn-01 → 10.20.0.2/16), `batman-adv.conf`
  (the real `batctl` command set — there is no batctl config file),
  `gate-advertisement.conf` (any MBN with an uplink advertises,
  `batctl gw_mode server`; without one, `gw_mode off`), and
  `mesh-up.sh` (operator bring-up, installed executable, never run by
  the installer — ADR-010).
- LoRa + Meshtastic + Reticulum: `meshtastic-channel.yaml` (real
  export shape, LONG_FAST / US, PSK by secret-file path only) and
  `reticulum.conf` (real RNS config: LoRa PipeInterface + Mesh UDP
  Interface over `bat0:4242`). The LoRa sim uses the documented
  profile floor (1 s, 5% loss, 1 kbps); LoRa hops carry hop penalty
  100 vs HaLow 30, so a HaLow drop fails over to LoRa without the
  peer disappearing.
- `install-mbn.sh` is a full provisioner (HaLow/BATMAN-adv, LoRa/
  Meshtastic, Reticulum + identity — `rnid -g` once, 0600, never
  logged, deferred to first boot when no Reticulum tooling is
  present — LoRa serial bridge, rnsd unit installed-not-enabled).
- `ngpfi mesh peers` (and `--json`) merges the BATMAN-adv originator
  table with the Reticulum peer table and converges after a node
  removal.
- The emulator is interface-compatible by construction: the ONLY
  hardware-dependent line in `reticulum.conf` is the PipeInterface
  `command`. The adapter test proves it (RNS's own parser, real
  Meshtastic protobufs, batctl grammar).

### L5 overlay (ADR-015)

- One overlay per node (`security.wireguard_overlay`): `raw` →
  `overlay/wg0.conf` (overlay /32s from the top of the mesh /16,
  gn-01 → 10.20.0.201, `@WG_PRIVATE_KEY@` placeholder),
  `tailscale` → `overlay/tailscale-up.sh` (authkey by 0600 secret
  file, `--advertise-routes=<mesh subnet>`), `zerotier` →
  `overlay/zerotier-join.sh` (`@ZEROTIER_NETWORK_ID@`, 16 hex).
  No key material is ever rendered; no paid dependency (Tailscale
  free tier or headscale, ZeroTier free tier). Installers install +
  validate, never activate.
- DTN hooks only: `p4-enter` → enable-queue, `uplink-up` →
  flush-queue, `p4-leave` → disable-queue on `dtn-queue.json`
  (`dtn-hook.sh`, file operations only). The DTN daemon is Phase 4.

### Gateway HA (ADR-016)

- keepalived model per RFC 3768 (MASTER advertises every
  `advert_int`; BACKUP promotes after 3×`advert_int` + skew;
  preempt on; no `auth_pass` — the election is protected by
  nftables). Phase 3 measures the promotion wall-clock and reports
  it honestly; the 10 s target is a G5 gate, re-verified in Phase 5.

## Phase map

- Phase 0 (done): CLI, schema + validator, deterministic renderer,
  `doctor`, failover state machine, sim skeleton, CI.
- Phase 1 (done): gateway + edge installers, L2 generators, service
  plane, split DNS, `apply` to real destinations, Wi-Fi client
  interface (optimizer stub, ADR-012).
- Phase 2 (done): failover daemon, health probes, `ngpfi uplink *`
  live paths, routing drivers, DTN enable signal, optimizer
  subsystem (NYC free mesh Wi-Fi uplink, ADR-012 decided), chaos
  suite + 30-minute soak.
- Phase 3 (done): HaLow/BATMAN + LoRa/Meshtastic/Reticulum mesh,
  MBN installer, L5 overlay (Reticulum, WireGuard/Tailscale,
  ZeroTier), DTN hooks, gateway-HA promotion measurement.
- Phase 4: DTN service, deadmesh bridge + activation policy, reboot survival.
- Phase 5: controller plane, renderer service, dashboards, alerts, web UI.
- Phase 6: hardening, signed release, full doc verification.
