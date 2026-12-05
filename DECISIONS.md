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

## ADR-007 — `ngpfi apply` writes to real destinations (with --root)

- **Status:** Accepted (Phase 1)
- **Context:** Phase 0 `apply` wrote rendered artifacts to a staging
  area (`<state-dir>/applied/<node-id>/<artifact>`). Phase 1 must
  provision real nodes: nftables rulesets, dnsmasq drop-ins, UCI
  bundles, systemd units, and service-plane files each have a real
  home. Tests and CI still need a safe, non-destructive form.
- **Decision:** `apply` maps each artifact to its real destination
  under a root: `/` on a live system (requires root), or `--root <dir>`
  for testing/sandboxing. `--plan` / `--dry-run` preview with unified
  diffs and write nothing. `--dir` keeps the Phase 0 staging layout.
  The destination map lives in `cli/internal/apply` (one function per
  role). Two artifacts may share a destination only when their bytes
  are identical (the deployment-wide `split-dns.conf`); a real
  collision is a hard error, never a silent flip.
- **Consequence:** `apply --root` supports one gateway and one edge
  node per root. Multi-gateway HA (Phase 5) will need per-node apply
  selection — a new ADR then, not a silent extension now.

## ADR-008 — Split DNS via dnsmasq drop-in, local-first

- **Status:** Accepted (Phase 1, per spec §6.5)
- **Context:** `*.mesh.local` must resolve to the service plane even
  when every uplink is down, while everything else goes to the gateway
  resolver / active uplink. The resolver must be one file both the
  gateway and the edge node can run.
- **Decision:** A single deployment-wide dnsmasq drop-in
  (`split-dns.conf`, installed to `/etc/dnsmasq.d/` on both roles):
  `local=/mesh.local/`, per-app `address=` lines, wildcard
  `address=/mesh.local/<service-plane .1>`. Explicit upstreams are
  honoured verbatim and pinned with `no-resolv` + `strict-order` so a
  dead uplink cannot silently fall back to `/etc/resolv.conf`;
  upstream `system` means "read /etc/resolv.conf". The drop-in is
  interface-free and DHCP-free so it can be tested standalone.
- **Consequence:** Gateway and edge render byte-identical
  `split-dns.conf` (shared header), so both map to one destination
  safely (ADR-007). The e2e test proves all-uplinks-down isolation
  against a dead upstream.

## ADR-009 — Layer templates are the single source of truth; render embeds a mirror

- **Status:** Accepted (Phase 1)
- **Context:** L2/L3 artifact bodies belong under `layers/` (the
  architecture's home for them), but the CLI must ship as one static
  binary — and `go:embed` cannot reach outside its own package
  (`..` paths are rejected).
- **Decision:** Canonical templates live under `layers/*/templates/`;
  `cli/internal/render/templates/` holds a byte-identical mirror that
  render embeds. `TestTemplatesMatchLayers` fails the build if the two
  drift. Substitution is plain `{{PLACEHOLDER}}` replacement (no
  template engine), so nftables/UCI braces pass through untouched.
- **Consequence:** Editing a template means editing both copies (or
  the test fails loudly). If a future Go version allows embedding
  outside the package, the mirror can be deleted — a new ADR then.

## ADR-010 — Installers validate, never activate

- **Status:** Accepted (Phase 1)
- **Context:** A provisioning installer that loads a firewall ruleset,
  flashes an image, or enables a daemon can lock the operator out,
  brick the node, or start a placeholder service that restart-loops.
- **Decision:** Installers install + validate, never activate: the
  nftables ruleset is installed and checked (`nft -c -f`, or a
  structural check where netlink is unavailable) but NOT loaded
  (operator runs `nft -f ...` by hand); the OpenWrt image is verified
  (checksum) but never flashed; the UCI bundle applies at first boot
  via `uci-defaults/50-ngpfi` (or `uci import` on a live OpenWrt
  host); DTN/deadmesh/health-probe units are installed but NOT enabled
  (daemons land in Phases 2/4); compose files are validated with
  `docker compose config` but never started.
- **Consequence:** A provisioned node needs three operator steps to go
  live (flash image, `nft -f`, start containers) — each is one
  command, documented in `docs/deployment-guide.md`.

## ADR-011 — Simulation e2e: real binaries, modelled uplinks, sandbox caveats stated

- **Status:** Accepted (Phase 1)
- **Context:** Gate G1 needs executable evidence that split DNS works
  and a client reaches the Internet via P3 — but CI and this VM have
  no radios, and this VM blocks UDP `sendto` (EPERM) and netlink.
- **Decision:** The e2e test (`tests/e2e/split-dns-and-uplink.py`)
  runs the REAL `ngpfi render` output through a REAL dnsmasq, REAL
  `dig`, the REAL fault-injector API, and the REAL radio-emulator
  proxy loop; only the uplinks and the Internet are modelled (dead
  upstream address, UDP echo peer). Where the sandbox blocks a
  transport, the test adapts the TRANSPORT, never the assertion:
  DNS over TCP (`dig +tcp`), proxy loop over AF_UNIX socketpairs
  injected into the same `_proxy_loop`. `make sim` runs the e2e only
  when dnsmasq + dig exist and says so when it skips; `make e2e`
  hard-requires them.
- **Consequence:** A green `make sim` on a host without dnsmasq/dig
  does NOT prove split DNS — the skip is printed, not hidden. The
  gate evidence is the `make e2e` run on a host that has them.

## ADR-012 — Optimizer subsystem (NYC free mesh Wi-Fi uplink) — Phase 2 intent

- **Status:** Proposed (Phase 1 stub — NOT a decision yet)
- **Context:** Stephen's scope addition (2026-12-05): NYC free mesh
  Wi-Fi — NYC Mesh community nodes (nycmesh.net) and NYC public free
  Wi-Fi such as LinkNYC kiosks — should be a first-class uplink source
  for the Gateway Node (and Edge Nodes with a Wi-Fi client interface).
  Phase 1 keeps the gate small: only the Wi-Fi client interface
  provisioning (optional `wlan` interface, disabled by default, no
  credentials rendered) and this note.
- **Intent (to be decided in Phase 2):** recommended tier placement is
  P1-class alongside DePIN — a free community uplink, strict-priority
  semantics preserved, hysteresis R4 still applies. The full Phase 2
  work: discovery/attach as Wi-Fi client; captive-portal detection
  with auth surfaced to the operator via CLI + web UI, NEVER bypassing
  auth, never using/storing anyone else's credentials, never
  hardcoding credentials; automated re-auth ONLY with
  operator-supplied credentials via a secret file (never in config or
  artifacts) and only where terms permit; probe/score/rank candidates
  (signal, latency, loss, lightweight bandwidth probes) integrated
  with the failover state machine; optimizer selection driving the
  same policy-routing marks/tables and failover timings; sim harness
  gains an emulated NYC Mesh Wi-Fi uplink (variable
  bandwidth/latency, captive portal that must be cleared before
  traffic flows, injectable outages) gated in Phase 2 chaos tests
  (failover to AND from NYC Wi-Fi; portal-present-but-unauthenticated
  MUST NOT route traffic; portal-cleared); legal guardrails (client
  use per terms only, no resale, no unauthorized access;
  `docs/legal-compliance.md` NYC Mesh / public Wi-Fi terms section;
  `ngpfi validate` warns if portal auto-auth is configured without a
  credentials secret file, fails on `resale: true` as already
  specified); docs + final ADR for tier placement and portal policy;
  troubleshooting entries; dashboard/alerts in Phase 5.
- **Consequence:** Phase 1 ships the interface and nothing else. The
  final tier-placement decision, portal policy, and all optimizer
  behaviour belong to Phase 2 — this stub must not be read as approval
  of any of them.
