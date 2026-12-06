# Architecture — NGP-FI

> **Status: Phase 6.** The failover daemon, health probes, policy
> routing drivers, the NYC Wi-Fi optimizer, the mesh/overlay, the
> DTN/deadmesh daemons (Phase 4), the controller plane (Phase 5),
> and the Phase 6 hardening (API token auth, read-only
> services/logs/doctor rows, webhook bearer token, release signing)
> are built (below). The services/logs/doctor rows are read-only in
> Phase 6; only `POST /api/v1/services/{name}/start|stop` remain
> 404 (CLI-only by design, ADR-032). Nothing here claims a
> real-keepalived proof: promotion is proven by the sim measurement
> on the rendered `keepalived.conf` plus `keepalived -t` validation
> (ADR-025). No agent protocol exists — remote nodes without mesh
> evidence report `unreachable`, never invented as healthy
> (ADR-029); that was the design in Phase 5 and it is unchanged in
> Phase 6.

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

## Phase 4 — what was built

### DTN queue service (ADR-019/020)

`cli/internal/dtn`: append-only JSON-lines WAL (`dtn/wal.log`, fsync
on every record) + opaque payload files (`dtn/payloads/<id>.bin`) +
snapshot (`dtn-queue.json`, Phase 3 format extended with
`priority`/`seq`) + flock + delivery audit log
(`dtn-deliveries.jsonl`). Enqueue order is payload → WAL → snapshot;
replay stops at the first torn WAL line and truncates it (kill -9
recovery); no WAL → snapshot load; orphan payloads reaped on open;
compaction past 512 WAL lines. Delivery is at-least-once (Send, then
dequeue record). Priority classes are strict — interactive > bulk >
background, FIFO within a class by sequence — and flush stops at the
first transport error. BPv7 subset: bundle model, persistent queue,
priority scheduling, flush ordering, delivery log, and metrics are
implemented; CBOR wire encoding, custody transfer,
fragmentation/reassembly, expiry, Reticulum/LoRa carriage, and
automatic capture of failed IP traffic are deferred and never claimed.

### Deadmesh SOCKS5 bridge (ADR-021)

`cli/internal/deadmesh`: minimal RFC 1928, no-auth, CONNECT-only
(other commands → 0x07; UDP ASSOCIATE → 0x07), ATYP 0x01/0x03/0x04,
10 s dial timeout. Policy is enforced in code: the bridge starts only
on P4 (`ErrNotP4` otherwise; `deadmesh serve` refuses outside P4,
exit 3), drains in-flight sessions (5 s grace, then force-close) on
recovery. State file `deadmesh-state.json` + `deadmesh.lock`.

### Daemon integration (ADR-022)

The daemon opens the DTN store at startup (logs recovered depth),
serves `GET /metrics` on loopback (default `127.0.0.1:9100`,
configurable, `""` disables; the actual address is in
`metrics-addr`), starts the deadmesh bridge on `dtn-enabled` and
stops it on `dtn-disabled`, runs the DTN hook (`NGPFI_DTN_HOOK` →
`/usr/local/lib/ngpfi/dtn-hook.sh` → inline file-op fallback with a
warning), and flushes on uplink-up, on a 60 s timer (only while
active ≠ P4), or on a `dtn-flush-requested` marker. Metrics are
derived at scrape time from the WAL and the delivery log — no extra
persisted counters, so a crash cannot desync them.

## Phase 5 — what was built

### Controller plane (ADR-023, ADR-029)

`cli/internal/controller` is a pure library hosted as an in-daemon
loop behind `ngpfi daemon --controller` — no separate process or
binary. Inventory is the config file's `nodes[]` enriched (never
replaced) by mesh-peer liveness (`ngpfi controller inventory`);
role validation allows ≤1 controller and 1–2 gateways, and the HA
pair is the first two gateways in config order (O-5, ADR-025).
Health aggregation (`ngpfi health`, `ngpfi controller health`)
reads only what it can observe: local state files + mesh peers.
A config node with no mesh evidence is `unreachable (no agent
protocol exists)`, never invented as healthy; stale state (>3×
the probe interval) is `stale`; overall is `degraded` on P4, stale
state, an unreachable node, a firing critical alert, or deadmesh
active while the tier is not P4. `ngpfi health` reads state files
directly (no daemon needed); exit 0 ok / 4 degraded / 3 only when
unprovisioned (no config and no state files at all).

### REST API + embedded web UI (ADR-024)

One address serves `/metrics` + `/api/v1/*` + `/` — the daemon's
existing `net/http` server, loopback by default (`127.0.0.1:9100`),
MGMT-VLAN bind behind the nftables rule for multi-node scrape.
Token auth is built in Phase 6 (ADR-031): with `NGPFI_API_TOKEN`
set, every endpoint except `GET /api/v1/health` and
`GET /api/v1/openapi.yaml` requires `Authorization: Bearer
<token>` (401 otherwise); without a token the API is loopback-only
by default. Non-loopback binds are MGMT-VLAN-only, with loopback +
SSH forward as the fallback.
All endpoints return the frozen envelope
`{"status": "ok"|"degraded"|"error", "data": {...}, "message": "..."}`;
exit-code → HTTP: 0→200, 2→422, 3→412, 4→200 + degraded. The static
SPA (`cli/internal/webui`, embedded via `go:embed`, no Node/build
step) polls the API every 5 s and has five sections (Uplink /
Optimizer / DTN / Deadmesh / Alerts). The services/logs/doctor
rows are read-only in Phase 6 (ADR-032): `GET /api/v1/services`,
`GET /api/v1/logs`, `GET /api/v1/doctor` return live data;
`POST /api/v1/services/{name}/start|stop` return 404 — service
mutations stay CLI-only. `docs/api/openapi.yaml` is the hand-written
minimal OpenAPI 3.1 spec, pinned byte-identical to the handler spec
by test.

Implemented endpoints: `GET /api/v1/version|health|uplink/status|
mesh/peers|dtn/queue|optimizer/status|deadmesh/status|alerts|
controller/inventory|ha/status`, `POST /api/v1/uplink/failover|
dtn/flush`, `GET /api/v1/openapi.yaml`.

### Metrics (§4, ADR-027)

New metrics use the exact `ngpfi_*` names; the frozen DTN `dtn_*`
names are kept (`dtn_queue_depth`, `dtn_oldest_bundle_age_seconds`,
`dtn_bundles_enqueued_total`, `dtn_bundles_flushed_total`).
`ngpfi_dtn_queue_depth` never existed — a dashboard or rule that
references it shows empty panels / never fires.

| Metric | Meaning |
|---|---|
| `ngpfi_uplink_healthy{tier}` | 1 when the tier's last probe was healthy |
| `ngpfi_uplink_active{tier}` | 1 for the active tier, 0 for the others |
| `ngpfi_uplink_latency_ms{tier}` | Last probe latency (−1 omitted, never a fake 0) |
| `ngpfi_uplink_transitions_total` | Failover transitions (counter) |
| `ngpfi_p1_source_info` | 1, labelled with the P1 source (`depin`/`nycwifi`) |
| `ngpfi_optimizer_score{network}` | Candidate score; ineligible/portal candidates report 0 |
| `ngpfi_optimizer_selected{network}` | 1 for the selected network |
| `ngpfi_optimizer_candidates` | Eligible candidate count |
| `ngpfi_optimizer_enabled` | 1 when the optimizer is enabled |
| `ngpfi_mesh_peers` | Mesh peer count |
| `ngpfi_mesh_peer_tq{node}` | Per-peer link quality |
| `ngpfi_deadmesh_active` | 1 while the deadmesh bridge is up |
| `ngpfi_ha_master` | 1 when this node holds the VIP (omitted when no `ha-state.json` exists) |
| `ngpfi_alerts_firing{alert,severity}` | 1 per firing alert |

A DTN-store-nil `/metrics` returns 200 with the non-DTN metrics +
a `# ngpfi: dtn store unavailable` comment, not 503.

### Dashboards + Prometheus (ADR-028)

Two real Grafana dashboards replace the 3-panel stub, rendered as
importable JSON (no `#` header — provenance lives in each file's
`description` field): `grafana/ngpfi-uplink.json` (UID
`ngpfi-uplink`, 10 panels: per-tier health/latency, P1 source,
optimizer scores vs the DePIN reference 70, HA master) and
`grafana/ngpfi-dtn-deadmesh.json` (UID `ngpfi-dtn`, 8 panels: DTN
depth/age, enqueued/flushed rates, deadmesh, firing alerts). Every
panel query references only the §4 metrics above (enforced by the
render, doctor, and chaos tests). Datasource UID `ngpfi-prom`.
Prometheus runs on the controller and scrapes gateways over the
MGMT VLAN at `<mgmt-ip>:9100` (per-node mgmt IP: 1 + index of the
node in `cfg.Nodes` into the mgmt subnet — gn-01 first →
10.20.99.1), loopback otherwise. Grafana/Prometheus packages are
installed by the operator; Phase 5 ships config only (O-3).

### Alert rules (ADR-026)

Two evaluators, one name set. The in-daemon evaluator writes
`alerts.json` + `ngpfi.log` lines (layer `l6-controller`) and
optionally POSTs `NGPFI_ALERT_WEBHOOK` when the firing set changes;
the rendered Prometheus rules (`alert-rules.yml`, 8 rules) share
the names, thresholds, and `for` durations. `GatewayDown`
(`up{job="ngpfi-gateway"} == 0`) is Prometheus-only by nature —
only Prometheus can see a gateway that stopped scraping, so it
never appears in `alerts.json`. The other seven —
`UplinkTierDown` (90 s), `AllUplinksDown` (90 s, critical),
`DTNBacklogHigh` (5 m, >100), `DTNOldestBundleStale` (5 m,
>3600 s), `DeadmeshActiveWhileUplinkUp` (5 m, critical),
`HAPromotion` (0 s, info), `OptimizerNoCandidates` (10 m) — fire
in both. No Alertmanager in Phase 5. The controller loop seeds its
`firstSeen` clock from the previous `alerts.json` on restart so a
restart does not reset `for` clocks.

### Gateway HA (ADR-025)

`ngpfi render` emits a real `keepalived.conf` per gateway in HA
deployments (≥2 gateways; first = 100/MASTER, second = 90/BACKUP;
VIP 10.20.0.1, VRID 51, advert_int 1, preempt, no `auth_pass`) +
`keepalived.service` (installed, never enabled) + a VRRP
multicast nftables rule (`ip protocol 112 accept` on mesh).
`ngpfi-ha-notify <master|backup|fault> <node-id>` writes
`ha-state.json` atomically; the daemon reads it for
`ngpfi_ha_master` and the `HAPromotion` alert. `install-gateway.sh`
step 13 installs keepalived only when the artifact exists
(2-gateway deployment); package install only on a live
non-`--root` run as root, otherwise it logs the manual command.
The 2-gateway fixture is `config/examples/gateway-ha-two.yaml` —
`full-five-node.yaml` stays 1-gateway (O-4). Promotion within 10 s
is a hard gate, measured by the sim on the rendered conf
(3.67–3.68 s measured). The real-keepalived ladder
(`keepalived -t -f`, VIP assignment, VRRP multicast) is reported
by the test; in this sandbox rungs 2–3 cannot run (multicast
sendto blocked with EPERM, raw sockets unavailable, VIP
assignment needs CAP_NET_ADMIN) — never write "verified against
real keepalived" for a sandbox run.

## Phase 6 — what was built

### API token auth (ADR-031)

`NGPFI_API_TOKEN` on the daemon process enables bearer auth on the
API: every endpoint except `GET /api/v1/health` (liveness) and
`GET /api/v1/openapi.yaml` (public spec) requires
`Authorization: Bearer <token>` and answers 401 otherwise
(constant-time compare; the token is never logged or rendered).
Without a token the API is loopback-only by default; a non-loopback
bind without a token logs a warning at startup. The web UI sends
the token from `localStorage` when present (it never ships one).

### Read-only services/logs/doctor rows (ADR-032)

`GET /api/v1/services` (the same list `ngpfi services list`
returns), `GET /api/v1/logs?layer=L4` (structured log lines from
`ngpfi.log`), and `GET /api/v1/doctor` (the `ngpfi doctor` check
matrix) are live, read-only endpoints. `POST
/api/v1/services/{name}/start|stop` answer 404 — starting and
stopping services is a privileged executor action that stays
CLI-only (`ngpfi services start|stop`). No agent protocol was
built: the API reports only what the daemon can observe locally.

### Webhook bearer token (ADR-033)

The optional alert webhook (`NGPFI_ALERT_WEBHOOK`) accepts
`NGPFI_ALERT_WEBHOOK_TOKEN`, sent as an `Authorization: Bearer
<token>` header on the change-only POST. The token value and the
URL are never logged; a webhook URL that itself carries a secret
token in the query string remains an operator error the code
cannot fix — put the secret in the header, not the URL.

### Release signing (ADR-035)

`make release` produces checksummed amd64 + arm64 tarballs +
`SHA256SUMS`; `make release-sign` signs them with the releaser's
own GPG key (`GPG_KEYID` + `GNUPGHOME`, one line — see
`SIGNING.md`). No key is generated, stored, or shipped by the
repo. Without a key, `make release-sign` exits 2 and prints the
releaser step; signing is never faked. Until a releaser signs,
artifacts are checksummed-but-unsigned — the G6 gate reports
PASS-except-signing, not a full PASS on the signed-release box.

### Toolchain (ADR-034)

Go 1.27.4 (the build/test/CI toolchain). Go 1.23.0 carried 45
reachable stdlib vulnerabilities and 1.23.12 still carried 37
fixed only in 1.24.9+; `govulncheck` is clean on 1.27.4.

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
- Phase 4 (done): DTN service, deadmesh bridge + activation policy,
  reboot survival.
- Phase 5 (done): controller plane, REST API + embedded web UI,
  `ngpfi_*` metrics, Grafana dashboards + Prometheus scrape design,
  alert rules (in-daemon + Prometheus), gateway HA as a rendered
  artifact, `install-controller.sh`, `ngpfi doctor` controller checks.
- Phase 6 (done): hardening — API token auth, read-only
  services/logs/doctor API rows, webhook bearer token, release
  signing flow, full doc verification against the built system,
  `ngpfi doctor` full check matrix, fresh-install smoke test.
  Release artifacts are checksummed; signing is the releaser's
  one-line step (ADR-035). No agent protocol was built in any
  phase; remote-node health still comes from mesh peers only
  (ADR-029).
