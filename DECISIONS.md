# NGP-FI — Architecture Decision Records

One entry per non-obvious choice. Format: Context / Options / Decision /
Consequence. Decisions are binding for later phases unless superseded by a
new ADR that names the old one.

## ADR-001 — CLI + orchestration language: Go

- **Status:** Accepted (Phase 0)
- **Context:** The CLI must run on x86-64 gateway PCs and ARM64 Android-adjacent
  hosts, ship as one file, and stay maintainable by a small team. Candidates:
  Go, Rust, Python.
- **Options:**
  - Go — single static binary, trivial cross-compile (`GOARCH=arm64`),
    large stdlib, fast builds, garbage-collected.
  - Rust — single static binary, no GC, steeper learning curve, slower builds.
  - Python — no compile step, but needs a runtime on every node and is
    harder to ship as one file.
- **Decision:** Go. Single static binary, `GOOS/GOARCH` cross-compile to
  ARM64, stdlib-first (only dependency in Phase 0 is `gopkg.in/yaml.v3`,
  vendored so builds work offline).
- **Consequence:** `make build`/`make release` produce amd64 + arm64 binaries
  from one tree. Contributors need a Go 1.23+ toolchain; CI installs it.
  If a component later needs hard real-time or no-GC guarantees, it can be a
  separate Rust binary behind the same CLI — that would be a new ADR.

## ADR-002 — Config format: YAML + JSON Schema, hand-rolled subset validator

- **Status:** Accepted (Phase 0)
- **Context:** Config must be human-editable and machine-validated (§5).
  Full JSON-Schema validator libraries pull in large dependency trees.
- **Options:**
  - Adopt `santhosh-tekuri/jsonschema` (full draft 2020-12 support).
  - Implement the subset our schema actually uses
    (type/required/properties/additionalProperties/enum/pattern/minimum/
    maximum/items/minItems) in ~200 lines of stdlib Go, driven by the real
    `config/schema/ngpfi.schema.json` file (embedded with `go:embed`).
- **Decision:** Hand-rolled subset validator, driven by the schema file
  itself. The schema stays the single source of truth; the validator is
  tested against every keyword the schema uses. If the schema later needs a
  keyword outside the subset (`$ref`, `oneOf`, `format` assertions), the
  validator must grow first — a test asserts the schema uses no
  unimplemented keyword.
- **Consequence:** Zero extra dependencies, offline builds, and validation
  failures name the exact JSON path. Risk: schema/validator drift — mitigated
  by the keyword-coverage test.

## ADR-003 — Gateway OS: OpenWrt x86 primary, OPNsense alternate

- **Status:** Accepted (Phase 0, per spec §5)
- **Context:** Gateway needs policy routing, multi-WAN failover, Docker.
- **Decision:** OpenWrt x86 is the primary gateway target (Docker on the
  gateway itself, UCI templating); OPNsense config.xml templates are the
  alternate target. Renderers emit both shapes from the same config.
- **Consequence:** `ngpfi render` for a gateway emits an OpenWrt UCI bundle
  by default; `--target opnsense` emits config.xml (Phase 1).

## ADR-004 — Failover state machine is a pure function

- **Status:** Accepted (Phase 0, per spec §6.2 R8)
- **Context:** Failover correctness is the system's hardest guarantee
  (no flapping, 3-failure down, 5-probe hysteresis).
- **Decision:** The state machine is `(state, event) -> (state, actions)`
  with no I/O, no clocks except an explicit `now` passed in the event, and
  no hidden side effects. Probing, routing changes, and DTN toggling are
  actions returned to the caller, never performed inside the transition.
- **Consequence:** Exhaustive unit tests can enumerate every
  (state, event) pair. The daemon (Phase 2) is a thin loop around it.

## ADR-005 — Simulation instead of hardware in CI

- **Status:** Accepted (Phase 0, per spec §9)
- **Context:** CI has no HaLow/LoRa radios. Gates G1–G5 still require
  failover, mesh, and DTN evidence.
- **Decision:** Userspace emulators behind the same interfaces real
  hardware uses (UDP/TCP proxies with configurable bandwidth/latency/loss;
  a fault-injector HTTP API; docker-compose topologies). An adapter test
  proves swapping emulator for hardware is config-only.
- **Consequence:** CI can run every gate. Emulator fidelity limits must be
  stated in `sim/README.md` and never papered over in gate reports.

## ADR-006 — No release signing keys in-repo

- **Status:** Accepted (Phase 0, per spec §12)
- **Context:** `make release` must produce signed artifacts, but this repo
  must never hold a private key or a generated keypair.
- **Decision:** `make release` produces binaries + tarballs + SHA-256
  checksums only. Signing (GPG/cosign) is a manual releaser step using a key
  the releaser already holds; the release workflow documents the exact
  commands and verifies the checksum file. The G6 gate is not PASS until a
  signed release exists — the mechanism is deferred, not dropped.
- **Consequence:** Phase 0–5 releases are checksummed but unsigned; G6
  requires Stephen (or a designated releaser) to sign with their own key.
