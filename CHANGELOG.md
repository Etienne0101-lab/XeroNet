# Changelog — NGP-FI

All notable changes. Format: Keep a Changelog. Versions: `vMAJOR.MINOR.PATCH`
once the first release ships; Phase 0–5 use `0.N.0-phaseN` pre-release tags.

## [Unreleased]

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
