# Changelog — NGP-FI

All notable changes. Format: Keep a Changelog. Versions: `vMAJOR.MINOR.PATCH`
once the first release ships; Phase 0–5 use `0.N.0-phaseN` pre-release tags.

## [Unreleased]

## [0.2.0-phase1] — 2026-12-05
### Added
- Gateway installer (`installers/install-gateway.sh`): full provisioning —
  OpenWrt x86 image verify (never flash), UCI bundle apply + validation,
  policy-routing tables (100 depin / 101 tvws / 102 cell / 103 lora),
  nftables ruleset install (default-deny; validated, not loaded),
  health-probe unit, DTN + deadmesh placeholder units (installed, NOT
  enabled), split DNS. `--root` sandbox + `--dry-run`; real runs under
  `--root` are idempotent (tree-identical, 0 changed on run 2).
- Edge installer (`installers/install-edge.sh`): VirtualAP install
  (hostapd/dnsmasq/nftables, validated) + Termux profile + L3 service
  plane (Homedroid/Podroid compose files validated with
  `docker compose config`, never started; Termux proot profile).
- L2 generators: templates under `layers/l2-router/` (VirtualAP,
  OpenWrt x86, OPNsense) embedded by `ngpfi render` (ADR-009);
  `render --target opnsense` emits a well-formed `config.xml` instead
  of the UCI bundle; `uci-defaults/50-ngpfi` first-boot script;
  OpenWrt image build notes.
- L3 service plane: fixed app table on 10.20.20.0/24 (Jellyfin .11,
  Immich .12, Syncthing .13, AdGuard .21, Uptime Kuma .22,
  Vaultwarden .23, Termux .31); per-service compose files / proot
  profile rendered per edge node.
- Split DNS live (§6.5): one deployment-wide `split-dns.conf` drop-in
  (identical bytes on gateway and edge); explicit upstreams pinned with
  `no-resolv` + `strict-order`; local names resolve with all uplinks down.
- `ngpfi apply` against real destinations (ADR-007): `--root`,
  `--plan` / `--dry-run` with unified diffs, idempotent, destination
  collisions fail loudly; `--dir` keeps the Phase 0 staging layout.
- Wi-Fi client interface (optimizer stub, ADR-012): optional gateway
  `wlan` interface — UCI wireless bundle (sta, disabled by default),
  `wpa_supplicant-wlan.conf`, nftables forward/masquerade via wlan;
  no SSID or key ever rendered; gateway without Wi-Fi provisions cleanly.
- Radio emulator UDP proxy loop (`sim/radio-emulator`, Phase 1) with
  `--seed` / `--duration` / `--count`; self-test drives the real loop
  over AF_UNIX socketpairs (UDP sendto is blocked in this sandbox).
- E2E test `tests/e2e/split-dns-and-uplink.py` (`make e2e`): real dnsmasq
  on the rendered split-dns.conf, fault-injector all-tiers-down
  isolation, P3 failover + transit through the cellular proxy loop.
- `make test` now runs the installer idempotency suite (dry-run
  byte-exact + real `--root` runs); `make sim` runs the e2e test when
  dnsmasq + dig exist and reports the skip otherwise.
- `ngpfi doctor` Phase 1 checks: split-DNS drop-in, installed nftables
  rulesets, docker presence.
- Docs: deployment guide + architecture updated for the Phase 1 pieces
  actually built; ADRs 007–012 (incl. the Phase 2 optimizer intent stub).
### Changed
- VERSION 0.1.0-phase0 → 0.2.0-phase1.
- Gateway profile gains an optional `wlan: wlan0` interface; edge
  profile gains the `termux` service. Schema adds optional
  `interfaces.wlan`.
- Edge `dnsmasq.conf` now uses the configured upstream (was a hardcoded
  8.8.8.8); gateway nftables allows DNS from mesh/LAN (split DNS).
- `render --target` flag (openwrt | opnsense); `apply` defaults to real
  destinations under `--root` (`/` = live system, root required).

## [0.1.0-phase0] — 2026-12-05
### Added
- Repository scaffold per master-prompt §4 (Phases 0 portions).
- `ngpfi` CLI skeleton (Go): all §6.1 subcommands, `--json` output,
  exit codes 0/1/2/3/4.
- Config JSON Schema (`config/schema/ngpfi.schema.json`) + strict validator
  (unknown keys rejected; semantic checks: ACCA/rootable, DePIN provider,
  resale authorization, CIDR validity/overlap, duplicate node IDs).
- Deterministic `ngpfi render` (byte-identical across runs; tested).
- `ngpfi doctor` real preflight checks (hardware, radios, power, perms).
- Pure-function uplink failover state machine (§6.2 R1–R8) with exhaustive
  (state, event) tests.
- Simulation harness skeleton: fault-injector API + radio emulator +
  four docker-compose topologies.
- CI (amd64 + arm64): build, vet, test, secret scan.
- Docs: Phase 0 stubs for all eight §10 documents (scope only, no
  unimplemented features claimed).
