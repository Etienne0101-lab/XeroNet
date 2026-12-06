# NGP-FI — Next-Generation Platform for Free/Independent Connectivity

**One-liner:** an encrypted, self-healing, community-owned mesh with
multi-path resilient Internet egress and a legacy-hardware service plane.

NGP-FI (spec: `NGP-FI-WP-001 v1.0`) composes the strongest primitives from
existing platforms — HaLow + BATMAN-adv mesh, Reticulum encryption,
VirtualAP routing on rooted phones, Homedroid/Podroid/Termux services,
deadmesh-over-LoRa and DTN async resilience — into one deployable system.
Nothing here reimplements Reticulum, BATMAN-adv, Meshtastic, or DTN; NGP-FI
integrates the real implementations behind a declarative config.

> **Status: Phase 6 — hardening + release.** The CLI, config schema +
> validator, deterministic renderer, `doctor` preflight, failover
> state machine, gateway/edge installers, L2 generators, L3 service
> plane, split DNS, and `ngpfi apply` to real destinations exist and
> are tested — plus, as of 0.3.0-phase2, the live failover daemon
> (`ngpfi daemon`, probes every tier, switches the routing table,
> DTN auto-enable on P4), `ngpfi uplink status` / `failover` live
> paths, and the NYC free mesh Wi-Fi optimizer (P1-class source
> alongside DePIN, captive-portal gated) — and, as of 0.4.0-phase3,
> the HaLow + BATMAN-adv / LoRa + Meshtastic + Reticulum mesh (real
> configs, real MBN installer, real Reticulum handshake across the
> LoRa emulator, `ngpfi mesh peers`), the L5 overlay (Reticulum,
> raw WireGuard, Tailscale, ZeroTier — config generators + installers,
> DTN hooks only), and gateway-HA promotion measurement — and, as of
> 0.5.0-phase4, the DTN queue service + deadmesh SOCKS5 bridge
> (P4-only, reboot-surviving) — and, as of 0.6.0-phase5, the
> controller plane (inventory, health aggregation, alerting), the
> REST API + embedded web UI, `ngpfi_*` Prometheus metrics, two real
> Grafana dashboards, alert rules (in-daemon + Prometheus), and
> gateway HA as a rendered `keepalived.conf` with promotion inside
> 10 s — and, as of 0.7.0-phase6, API token auth, read-only
> services/logs/doctor API rows, webhook bearer token, the
> release-signing flow, and the full doc set verified against the
> built system. Release artifacts are checksummed; signing is the
> releaser's one-line step (see `SIGNING.md`). See `CHANGELOG.md`
> and `DECISIONS.md`.

## 60-second quickstart

```sh
git clone https://github.com/Etienne0101-lab/XeroNet.git
cd XeroNet
make build          # needs Go 1.27.4+ on PATH (or GO=/path/to/go make build)
./bin/ngpfi doctor
./bin/ngpfi validate config/examples/single-node.yaml
./bin/ngpfi render config/examples/single-node.yaml --out ./out
./bin/ngpfi uplink status --json
make test           # full suite: unit + fixtures + determinism
make sim            # simulation harness self-tests (no radios needed)
```

## Architecture (L0–L6)

```
L6  ORCHESTRATION   role assignment · health · failover · config render
L5  OVERLAY/SEC     Reticulum · WireGuard(Tailscale) · ZeroTier · DTN
L4  UPLINK PLANE    P1 DePIN → P2 TVWS/SAT → P3 Cellular → P4 deadmesh/LoRa
L3  SERVICE PLANE   Homedroid · Podroid · Termux profiles
L2  ROUTER/CTRL     VirtualAP (edge) · OpenWrt/OPNsense (gateway)
L1  MESH/RADIO      HaLow+BATMAN-adv · LoRa+Meshtastic+Reticulum · Wi-Fi AP
L0  SUBSTRATE       Phones · PCs · radios · power management
```

Node roles: `en-*` Edge · `mbn-*` Mesh Backbone · `gn-*` Gateway ·
`cn-*` Controller. Roles are composable — one device may hold several in
collapsed mode — but separation is the default. Full layer diagram, data
flow, and role taxonomy: `docs/architecture.md`.

## CLI

```
ngpfi init | validate | render | apply | role set
ngpfi health | uplink status | uplink failover <tier>
ngpfi mesh peers | dtn queue | dtn flush
ngpfi services list|start|stop | logs | doctor | version
```

Every command supports `--json`; exit codes: `0` success · `1` generic
error · `2` validation error · `3` precondition unmet · `4` degraded.

## Uplink failover (strict priority)

P1 DePIN (100) → P2 TVWS/satellite (80) → P3 Cellular (50) →
P4 deadmesh/LoRa (10). A tier is DOWN after 3 consecutive probe failures
(30 s interval); a higher tier preempts only after 5 consecutive healthy
probes. Entering P4 enables the DTN queue automatically. The state machine
is a pure function (`cli/internal/failover/`) — see `docs/architecture.md`.

## Configuration

One YAML file provisions the whole deployment. Schema:
`config/schema/ngpfi.schema.json`. Examples: `config/examples/`
(single-node, three-node-mesh, full-five-node). Profiles per role:
`config/profiles/`. Validate before you deploy:

```sh
./bin/ngpfi validate my-network.yaml
```

`validate` rejects unknown keys and cross-field contradictions (e.g.
`power.mode: acca` with no rootable node, a `depin` uplink with no DePIN
adapter config, `resale: true` without `legal.authorization_ref`).

## Installers (Phases 1/3/5 — built)

`installers/install-{gateway,edge}.sh` — full provisioning, idempotent,
`--dry-run` and `--root <dir>` (sandbox) supported. `install-mbn.sh`
(Phase 3) and `install-controller.sh` (Phase 5) are full provisioners
too. Gateway: OpenWrt image verify + UCI bundle + policy routing +
nftables (installed, not loaded) + split DNS + placeholder units +
optional Wi-Fi client interface. Edge: VirtualAP + Termux profile +
Homedroid/Podroid/Termux service plane. See
`docs/deployment-guide.md`.

## Simulation (no radios in CI)

`sim/` holds userspace emulators behind the same interfaces real hardware
uses: a radio emulator (HaLow/LoRa/cellular link models), an uplink
fault-injector HTTP API, and docker-compose topologies
(`single-node`, `three-node-mesh`, `full-five-node`, `gateway-ha`).
See `sim/README.md`.

## Legal guardrails

- No resale of a residential ISP line: `resale: true` requires
  `legal.authorization_ref` or validation fails.
- Spectrum: FCC Part 15 unlicensed hardware only unless a TVWS database
  allocation / CBRS SAS registration is on file.
- Operators must verify jurisdiction-specific rules before deployment.
  See `docs/legal-compliance.md`.

## Contributing / docs

Docs live in `docs/` (architecture, deployment guide, operations runbook,
security model, legal compliance, hardware BOM, troubleshooting, API).
Every doc is verified against the built system — no aspirational claims.
Decisions: `DECISIONS.md` (ADRs). License: Apache-2.0.
