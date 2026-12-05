# Troubleshooting — NGP-FI

> **Status: Phase 0.** Entries below cover what exists today (build,
> validate, render, doctor, sim). The table grows to ≥ 25 entries as
> Phases 1–6 land; entries for unbuilt features are marked with their
> phase rather than written as if they worked.

| # | Symptom | Diagnosis | Fix |
|---|---|---|---|
| 1 | `make build` fails: `go: command not found` | No Go toolchain on PATH | Install Go 1.23+ (see README) or `GO=/path/to/go make build` |
| 2 | `go: cannot find main module` | Ran make outside the repo root | `cd` to the repo root (where `go.mod` lives) |
| 3 | `make test` fails on `vendor/` mismatch | `go.mod`/`go.sum` changed without re-vendoring | Run `go mod vendor` and commit the result |
| 4 | `ngpfi validate` reports `unknown key` | Config has a key not in the schema | Remove/rename the key; check `config/schema/ngpfi.schema.json` |
| 5 | `ngpfi validate` reports `missing required key` | A required top-level or nested key is absent | Compare against `config/examples/single-node.yaml` |
| 6 | `resale: true requires legal.authorization_ref` | Resale declared without authorization | Add `legal.authorization_ref` — or remove `resale: true` (see `docs/legal-compliance.md`) |
| 7 | `acca requires at least one node with rootable: true` | `power.mode: acca` but no rootable node | Set `rootable: true` on a rooted Android node, or use `power.mode: bypass` / `smart-plug` |
| 8 | `uplink "depin" is used but no "depin" adapter config is present` | Node lists an uplink with no provider block | Add `uplink.providers.depin: {adapter: mock}` (or `static`) |
| 9 | `ngpfi render` output differs between runs | Should not happen — determinism is tested | File a bug with both outputs; check for hand-edited files in `./out` |
| 10 | `ngpfi doctor` exits 4 (degraded) | Warnings only (e.g. no radios, no firewall tooling on a dev host) | Expected on a dev machine; on a provisioned node, address each warning |
| 11 | `ngpfi doctor` exits 3 (precondition) | A check failed (e.g. world-readable identity, < 1 GB free disk) | Read the failing check line and fix the underlying condition |
| 12 | `make sim` fails: `ModuleNotFoundError: yaml` | PyYAML missing | `pip install pyyaml` (topology validation needs it) |
| 13 | Installer prints `must run as root` | Installer ran without sudo | Re-run with `sudo`; `--dry-run` never needs root |
| 14 | `uplink failover` says `invalid tier` | Tier name not recognised | Use `p1|p2|p3|p4` or `depin|tvws|cellular|lora` |
| 15 | `dtn queue` exits 3 | DTN service not installed yet | Expected in Phase 0; DTN lands in Phase 4 |
| 16 | `services start <name>` exits 3 | Service plane not installed yet | Expected in Phase 0; service plane lands in Phase 1 |
| 17 | `ngpfi health` reports `unprovisioned` | No `ngpfi.yaml` found | Run `ngpfi init` or pass `--config <file>` |
| 18 | `role set` fails: `no node ... in ...` | Node id typo, or wrong config file | Check ids with `ngpfi validate --json <config>` / the config file |
| 19 | CI fails on `arm64` but passes on `amd64` | Arch-specific assumption (e.g. amd64-only path) | Reproduce with `GOARCH=arm64 go test ./...`; no amd64-only code is allowed |
| 20 | Gitleaks flags a file in CI | A secret-looking string entered the tree | Remove the secret, rotate it if it was real, and re-push |
| 21–25 | (Phase 1–5 entries) | Gateway/edge/mesh/DTN/controller symptoms | Land with their phases — see `docs/deployment-guide.md` |

## General approach

1. Reproduce with the smallest command (`ngpfi validate`, `ngpfi doctor`).
2. Re-run with `--json` for machine-readable output.
3. Check `DECISIONS.md` — the behaviour may be an accepted trade-off.
4. If a gate fails, quote the exact command + output; "it should work" is
   not a diagnosis.
