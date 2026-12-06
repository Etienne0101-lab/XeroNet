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

## ADR-012 — Optimizer subsystem (NYC free mesh Wi-Fi uplink) — DECIDED (Phase 2)

- **Status:** Accepted (Phase 2 — supersedes the Phase 1 Proposed stub above)
- **Context:** Stephen's scope addition (2026-12-05): NYC free mesh
  Wi-Fi — NYC Mesh community nodes (nycmesh.net) and NYC public free
  Wi-Fi such as LinkNYC kiosks — should be a first-class uplink source
  for the Gateway Node (and Edge Nodes with a Wi-Fi client interface).
- **Decision — tier placement:** NYC free mesh Wi-Fi is a **P1-class
  source alongside DePIN**. The failover state machine keeps its four
  tiers; P1 is Up when DePIN is up OR when an optimizer-selected NYC
  Wi-Fi network is up and eligible. The optimizer picks which source
  carries P1:
  - The optimizer scores every discovered candidate 0–100 from signal
    (30), latency (25), loss (15), usable bandwidth (30) — pure
    function, `cli/internal/optimizer`.
  - A candidate wins the P1 path when its score beats the DePIN
    reference score (**70**), or whenever DePIN is Down and the
    candidate is eligible. Source switches inside P1 are logged
    (`p1-source-changed`) but are NOT failover transitions — no R2/R4
    threshold was crossed, so the Transitions counter is untouched.
  - Strict priority (R3) and hysteresis (R4) apply to the P1 tier as a
    whole, unchanged: the machine still sees one P1 with one health.
  - Eligibility floors: portal must not be present, signal >= -85 dBm,
    usable bandwidth >= 256 kbps, network up. A down or portal-blocked
    network scores 0 and is never selected.
- **Decision — captive-portal policy:** a portal-present-but-
  unauthenticated network NEVER carries traffic. The auth step is
  surfaced to the operator (`ngpfi optimizer status`, the
  `portal_action_required` field in optimizer-state.json for the
  Phase 5 web UI). Authentication is never bypassed, nobody else's
  credentials are used or stored, nothing is hardcoded. Automated
  re-auth happens ONLY with operator-supplied credentials referenced
  via a secret file (`uplink.optimizer.credentials_secret`, path only,
  never a value in config or artifacts) and only where the network's
  terms permit client use. `ngpfi validate` WARNS (does not fail)
  when `portal_auto_auth` is set without a credentials secret file —
  unless the config also declares resale, in which case the existing
  resale rule fails validation outright.
- **Decision — legal guardrails:** client use per each network's terms
  only; no resale of the connection; no unauthorized access (see
  `docs/legal-compliance.md`, NYC Mesh / public Wi-Fi section).
- **Consequence:** `cli/internal/optimizer` (scoring, `iw` + sim
  scanners, 204 portal check), `ngpfi optimizer status` /
  `ngpfi optimizer portal-clear`, optimizer-state.json as the Phase 5
  metrics hook, sim harness gains the emulated Wi-Fi uplink
  (fault-injector `/wifi` endpoints, `nycmesh-wifi` / `linknyc`
  emulator profiles, `sim/topology/nyc-wifi.yml`), and the chaos
  suite gates failover to/from Wi-Fi and the portal gate. The Phase 1
  Wi-Fi client interface (wlan, disabled by default) is now attached
  by the optimizer when it selects a network.

## ADR-013 — Failover daemon, probers, and routing drivers (Phase 2)

- **Status:** Accepted (Phase 2)
- **Context:** The Phase 0 state machine is pure; Phase 2 must wire it
  to real probes and real routing without breaking its testability.
  The sandbox cannot do ICMP (raw sockets blocked), netlink, or Wi-Fi
  scans — but the gate still needs executable evidence.
- **Decision:**
  - One daemon (`ngpfi daemon`, unit `ngpfi-health-probe.service`):
    a thin loop around `failover.Transition`. Each cycle it reloads
    persisted state (so a CLI `uplink failover` is picked up live),
    runs the optimizer pass, probes every tier, feeds results into
    the machine, performs the returned actions, and persists state.
  - Probers share one interface (`cli/internal/prober`): Real
    (ping x2 anchors + curl HTTP 204 + dig; healthy at >= 2 of 4) and
    Sim (fault-injector HTTP API). A probe error counts as a failed
    probe — an unmeasurable tier cannot be trusted. The daemon fails
    fast at startup when the real prober's tools are missing.
  - Routing drivers share one interface (`cli/internal/routing`):
    IP (`ip rule` fwmark -> table, installed once and idempotent;
    `ip route replace default` in the main table AND the active
    tier's table, gateway learned from the interface's own default
    route, dev-only when there is none) and Model (writes
    routing-model.json; the sim/sandbox evidence path).
  - The rendered nftables ruleset does not mark packets, so the
    fwmark rules alone do not move traffic — the default-route switch
    is what moves it. That limitation is stated here, not hidden.
  - P4 (deadmesh/LoRa) has no IP default route: SetActive installs
    only the fwmark rule and records the switch; Internet traffic on
    P4 goes through the DTN queue + deadmesh bridge (Phase 4).
  - The DTN enable signal is a real, testable marker file
    (`<state-dir>/dtn-enabled`, present exactly while on P4) plus the
    `dtn_enabled` field in probe-state.json. The Phase 4 DTN daemon
    watches the marker.
  - Config `down_threshold`/`up_threshold` values that differ from
    the machine constants (R2 = 3, R4 = 5) are warned about at
    startup; the machine constants win. Making thresholds parameters
    of the machine is a Phase 6 cleanup, not a silent Phase 2 change.
- **Consequence:** `ngpfi uplink status` reads the daemon's
  probe-state.json (live per-tier latency, P1 source, transitions);
  `ngpfi logs -f` follows the daemon's structured event log;
  chaos tests drive the sim prober/routing and assert transition
  timings, not just final state. The 30-minute soak is the no-flap
  evidence (Gate G2 c).

## ADR-014 — Mesh + overlay integration (Phase 3)

- **Status:** Accepted (Phase 3)
- **Context:** Phase 3 must bring up the L1 mesh (HaLow + BATMAN-adv,
  LoRa + Meshtastic + Reticulum) and the L5 overlay without
  reimplementing any of the underlying systems, and prove the result
  in the sim harness where no real radios exist.
- **Decision:**
  - BATMAN-adv is the L2 mesh. NGP-FI integrates it through its real
    `batctl` command set and interface config — never a reimplemented
    OGM router. The sim models the OGM exchange faithfully per
    ADR-005 (originator table, TQ, purge timeout) and is the evidence
    path for mesh formation, node removal, and radio-loss failover.
  - Reticulum is the L5 overlay transport. Integrated through the
    real RNS config file (`/etc/reticulum/config`), real identities
    (`rnid -g`), and the real `rnsd` daemon — never reimplemented.
    The node identity file (`security.reticulum.identity_path`,
    default `/var/lib/ngpfi/reticulum`) is generated once on first
    install, stored 0600, never logged — distinct from rnsd's
    auto-managed transport identity under the config dir.
  - Meshtastic channel config is rendered in the real export shape
    (`channel_settings` + `lora_config`, LONG_FAST / US); the PSK is
    never rendered — it lives in `/var/lib/ngpfi/secrets/meshtastic.psk`
    (0600) and the installer substitutes it at install time.
  - Gate advertisement: any MBN with an uplink advertises Internet
    reachability to the mesh (`batctl gw_mode server`); without an
    uplink it runs `gw_mode off`.
  - LoRa is the fallback transport: a HaLow drop keeps the peer
    visible over LoRa (slower, lower TQ). The sim and the handshake
    test use the documented LoRa profile FLOOR (1 s latency, 5% loss,
    1 kbps) — not the ceiling (up to 30 s), at which OGM purge windows
    and a 3-packet handshake would take minutes. LoRa hops carry a
    higher hop penalty (100 vs HaLow 30) so a LoRa path always scores
    below the same-length HaLow path.
  - `ngpfi mesh peers` merges the BATMAN-adv originator table
    (`mesh-peers.json`) with the Reticulum peer table
    (`reticulum-peers.json`), with `--json`, and converges after a
    node removal.
  - The emulator is interface-compatible by construction: the ONLY
    hardware-dependent line in the rendered `reticulum.conf` is the
    PipeInterface `command` (the serial device). Swapping the sim
    bridge endpoint for the real serial bridge is a config change
    only — proven by the adapter test (`tests/e2e/mesh-adapter.py`),
    which parses the rendered config with RNS's own vendored
    configobj, resolves every interface type to a real
    `RNS.Interfaces` class, and builds real Meshtastic protobufs
    from the rendered channel config.
- **Consequence:** `cli/internal/mesh` (peer tables, prune, batctl
  parsing), `cli/internal/render` mbn artifacts are now real configs,
  `install-mbn.sh` is a full provisioner (HaLow/BATMAN-adv,
  LoRa/Meshtastic, Reticulum + identity, rnsd unit, serial bridge),
  the mesh sim (`sim/mesh-simulator/mesh_sim.py`) + LoRa bridge
  (`lora_bridge.py`) + HA sim (`sim/ha-simulator/keepalived_sim.py`),
  chaos tests for formation / node-kill / radio-loss
  (`tests/chaos/mesh-chaos.py`), the real Reticulum handshake
  (`tests/e2e/mesh-reticulum-handshake.py`), and the adapter test.
  `batctl` itself is not installed in the sandbox, so the command-set
  check is a structural grammar check — stated plainly, not dressed
  up as a batctl run.

## ADR-015 — Overlay VPN choices + DTN hooks (Phase 3)

- **Status:** Accepted (Phase 3)
- **Context:** The L5 overlay needs a remote-access VPN per segment
  (raw WireGuard, Tailscale, or ZeroTier) and clean DTN hooks, with
  no key material ever rendered and no paid dependency.
- **Decision:**
  - One overlay per node, selected by `security.wireguard_overlay`:
    `tailscale`, `zerotier`, `raw`, or `none`. Rendered per gateway
    node as `overlay/wg0.conf` (raw), `overlay/tailscale-up.sh`, or
    `overlay/zerotier-join.sh`.
  - No key material is ever rendered: WireGuard private keys are
    `@WG_PRIVATE_KEY@` placeholders substituted at install time from
    a 0600 secret file; Tailscale authkeys live in a 0600 secret file
    referenced by `--authkey-file`; ZeroTier network ids are
    `@ZEROTIER_NETWORK_ID@` placeholders (16 lowercase hex, validated
    on render, install, and in the overlay package tests).
  - Overlay /32s are carved from the top of the mesh /16
    (`10.20.0.200/24`); node mesh IPs live at `.1`–`.10`, so there is
    no collision. Gateway overlay IP = mesh base + 200 + node index.
  - No paid dependency: Tailscale free tier or self-hosted headscale
    (`--login-server`); ZeroTier free tier; raw WireGuard needs
    nothing. Installers install + validate, never activate (ADR-010).
  - DTN hooks (the daemon itself is Phase 4 — clean hooks only):
    `p4-enter` → enable-queue, `uplink-up` → flush-queue,
    `p4-leave` → disable-queue, on `dtn-queue.json`
    (`{bundles: [{id, destination, bytes, queued_at}]}`). The hook
    script `layers/l5-overlay/dtn/dtn-hook.sh` is file operations
    only, idempotent, and safe to run today; the Phase 4 daemon will
    call it on uplink transitions and honor the
    `dtn-flush-requested` marker.
- **Consequence:** `cli/internal/overlay` (WireGuard config +
  validation, Tailscale up script, ZeroTier id validation + join
  script, DTN hooks + queue validation), overlay installers under
  `layers/l5-overlay/{wireguard,zerotier}/`, `install-gateway.sh`
  step 10 (validates rendered overlay artifacts, prints operator
  steps, never activates), and the DTN hook contract in
  `layers/l5-overlay/dtn/hooks.md`.

## ADR-016 — Gateway HA / VRRP promotion measurement (Phase 3)

- **Status:** Accepted (Phase 3)
- **Context:** The gateway-ha topology needs a standby promotion path
  (VRRP/keepalived) that can be measured honestly in Phase 3, while
  the 10 s promotion target is formally a G5 gate.
- **Decision:**
  - keepalived model per RFC 3768: MASTER advertises every
    `advert_int`; BACKUP promotes after the master-down interval =
    3×`advert_int` + skew, skew = (256−priority)/256 s; preempt on.
    No `auth_pass` block — VRRP authentication is
    plaintext-equivalent, so the election is protected by nftables
    instead (ADR-010).
  - With `advert_int` 1 s and BACKUP priority 90, the master-down
    interval is ≈ 3.65 s and promotion lands at ≈ 3.7–4.7 s.
  - Phase 3 measures the promotion wall-clock and reports it
    honestly (`[MEASURED]` in `tests/chaos/ha-promotion.py`); it does
    NOT claim G5. Above-target promotion is reported, not hidden,
    and the test still passes on a bounded promotion (< 30 s) — the
    G5 gate re-verifies the 10 s target in Phase 5.
- **Consequence:** `sim/ha-simulator/keepalived_sim.py` (VRRP model +
  HTTP API + self-test), `sim/topology/gateway-ha.yml` (virtual IP
  10.20.0.1, VRID 51, gn-01 priority 100 MASTER, gn-02 priority 90
  BACKUP), `layers/l2-router/gateway-ha/keepalived.conf.tmpl`, and
  `tests/chaos/ha-promotion.py` (renders + structurally validates
  keepalived.conf for both gateways, kills MASTER, measures promotion,
  asserts preempt on return).

## ADR-017 — LoRa bridge re-frames HDLC with an opening FLAG (Phase 3, gate fix)

- **Status:** Accepted (Phase 3)
- **Context:** The Gate G3 b handshake failed repeatedly: the RNS Link
  established, but the responder never received the LRRTT packet that
  activates its side of the link, so no echo ever round-tripped and
  the initiator's link went stale and closed. Frame tracing showed the
  hub forwarding every frame while the responder's RNS only ever saw
  every other one.
- **Decision:** The hub re-adds the opening FLAG when forwarding a
  frame (FLAG + data + FLAG). RNS PipeInterface frames share one FLAG
  byte between consecutive frames (the closing FLAG of frame N is the
  opening FLAG of frame N+1), and the RNS HDLC decoder only buffers
  bytes while it is inside a frame — it enters a frame on a FLAG and
  delivers on the next FLAG. The hub splits the stream on FLAG bytes
  and therefore forwards data + closing FLAG only; a frame arriving
  without its own opening FLAG is silently dropped by the decoder, so
  the receiver delivered frames 2, 4, 6… and dropped 1, 3, 5… — the
  link request (frame 2) and the data packet (frame 4) arrived while
  the LRRTT (frame 3) did not. The transit delay is still modelled on
  the original frame length; the one re-added FLAG byte is framing
  overhead, not modelled traffic.
- **Consequence:** `sim/mesh-simulator/lora_bridge.py` `_pump`
  sends `bytes([FLAG]) + frame`; the module docstring records the
  shared-FLAG behaviour and the failure mode. The handshake then
  passes (15 checks, echo RTT 6806.7 ms on the LoRa floor).

## ADR-018 — Sim-only config substitution for the bat0 UDP interface; MBN unit rewrite idempotency (Phase 3, gate fixes)

- **Status:** Accepted (Phase 3)
- **Context:** Two further gate failures, both found by running the
  real tests rather than by inspection. (a) RNS hard-exits (255) when
  a configured interface's device does not exist: the rendered
  `reticulum.conf` binds its Mesh UDP Interface to `bat0`, which only
  exists after `mesh-up.sh` runs on real HaLow hardware, so no node
  could even start in the sandbox. (b) `install-mbn.sh` step 9
  rewrote the installed rnsd unit's ExecStart in place after copying
  it, so every second run saw a difference (rendered
  `/usr/local/bin/rnsd` vs installed `<venv>/rnsd`), backed the file
  up to `.ngpfi-bak`, and rewrote it — the installer was not
  idempotent when rnsd lives outside `/usr/local/bin`. A third latent
  race in the bridge (`_write_stats` used one shared tmp name from
  two pump threads) killed a pump thread with FileNotFoundError and
  silently stopped traffic in one direction; it only showed at low
  latency, where the threads collide.
- **Decision:**
  - The handshake test applies a second sim substitution alongside
    the PipeInterface command (ADR-005): any interface whose `device`
    does not exist on this host is set `enabled = no`. The rendered
    config is unchanged and is used verbatim on real hardware; RNS
    honours `enabled = no` (it only synthesises interfaces with
    `enabled` true). The adapter test still proves the shipped config
    parses under RNS.
  - `install-mbn.sh` step 9 applies the ExecStart rewrite to a temp
    copy and compares the FINAL bytes with `ngpfi_copy_if_changed`,
    so a second run is a no-op.
  - The bridge stats writer uses a per-thread tmp name
    (`<stats>.<thread-id>.tmp`) in the same directory, keeping the
    atomic replace.
- **Consequence:** `tests/e2e/mesh-reticulum-handshake.py`
  (two-substitution docstring + substitution loop + `-u` node
  invocation so logs survive hard exits + failure logs printed for
  all nodes and evidence kept on failure), `tests/e2e/reticulum_node.py`
  (`--loglevel`, default 4), `installers/install-mbn.sh` step 9,
  `sim/mesh-simulator/lora_bridge.py` `_write_stats`.

## ADR-019 — DTN store: WAL + snapshot + payload files, fsync on every record, at-least-once delivery (Phase 4)

- **Status:** Accepted (Phase 4)
- **Context:** The DTN queue must survive a hard reboot (kill -9) with
  bundles intact, and the daemon and the CLI are separate processes
  that both read and write the queue — neither may trust in-memory
  state. The Phase 3 contract (`dtn-queue.json`, `{bundles: [...]}`)
  already exists as the hook-visible snapshot; the Phase 4 store must
  keep it loadable by old readers while adding priority and ordering.
- **Decision:** Layout under the state dir: `dtn/wal.log` (append-only
  JSON-lines, fsync on every record) + `dtn/payloads/<id>.bin`
  (opaque payload, one file per bundle) + `dtn/lock` (flock) +
  `dtn-queue.json` (snapshot in the Phase 3 format extended with
  `priority`/`seq`; old readers ignore unknown fields) +
  `dtn-deliveries.jsonl` (audit log). Enqueue write order: payload
  (tmp + rename + fsync file + fsync dir) → WAL append + fsync →
  snapshot rewrite. Every operation reloads from disk under the flock.
  Replay stops at the first malformed WAL line and truncates there
  (torn tail from kill -9); no WAL → the snapshot loads via
  `overlay.ValidateDTNQueue` (a Phase 3 `{"bundles":[]}` loads empty;
  a missing priority reads as `bulk`). Orphan payload files (crash
  between payload write and WAL record) are reaped on Open.
  Compaction past 512 WAL lines rewrites the WAL as one snapshot
  record. Delivery is at-least-once: Send first, then the dequeue
  record + fsync. A crash between Send and the record can re-deliver
  one bundle after restart; recording dequeue before Send could
  silently lose one, which is worse. IDs are `b-%06d` from a store
  sequence; flush is strict priority (interactive > bulk >
  background) with FIFO within a class by `seq`, and stops at the
  first transport error.
- **Consequence:** `cli/internal/dtn` (`dtn.go` + `dtn_test.go`);
  `dtn queue` on a missing store is an empty queue (exit 0), a
  corrupt snapshot with no WAL is exit 1; `dtn enqueue` outside P4
  is allowed by design (operator/test path).

## ADR-020 — BPv7 subset: what Phase 4 implements and what it defers (Phase 4)

- **Status:** Accepted (Phase 4)
- **Context:** The master prompt asks for a "DTN Bundle Protocol v7
  queue service". Implementing the full BPv7 wire protocol (CBOR
  encoding, custody transfer, fragmentation, expiry, Reticulum/LoRa
  carriage) in Phase 4 would be a from-scratch DTN stack — exactly
  what the spec forbids for Reticulum/BATMAN-adv/Meshtastic. The
  queue, scheduling, and persistence are the Phase 4 deliverable; the
  wire is a seam.
- **Decision:** Implemented and claimed as done: bundle model,
  persistent queue, priority scheduling, flush ordering, delivery
  log, metrics. Deferred and never claimed as done: CBOR wire
  encoding, custody transfer, fragmentation/reassembly, bundle
  expiry, Reticulum/LoRa carriage, automatic capture of failed IP
  traffic. The `Transport` interface + `SinkTransport` (records the
  handoff to the restored IP uplink in the delivery log) is the seam
  the wire transport plugs into without touching the queue,
  scheduler, or CLI. No payload format is invented: a bundle is
  opaque bytes + destination + priority class.
- **Consequence:** `dtn.Transport` / `dtn.SinkTransport`;
  `docs/operations-runbook.md` and the DTN README state the subset
  plainly; `overlay.DTNBundle` gains `priority`/`seq` and
  `ValidateDTNQueue` validates priority + duplicate ids.

## ADR-021 — Deadmesh SOCKS5 bridge: P4-only, daemon-managed, drained on stop (Phase 4)

- **Status:** Accepted (Phase 4)
- **Context:** R5 requires the deadmesh bridge installed but INACTIVE
  until P4, never the default path while P1–P3 are healthy, and
  drained on deactivation. A bridge that could run on a healthy tier
  would silently bypass the failover policy and the firewall posture
  (default-deny) the whole platform is built on.
- **Decision:** Minimal RFC 1928 SOCKS5, no-auth, CONNECT-only (other
  commands → 0x07; UDP ASSOCIATE → 0x07), ATYP 0x01/0x03/0x04, 10 s
  dial timeout. Policy is enforced in code, not just in docs:
  `deadmesh.Start` returns `ErrNotP4` unless the caller says the
  active tier is P4, and `ngpfi deadmesh serve` refuses (exit 3)
  unless `failover-state.json` says P4. The daemon starts the bridge
  on `dtn-enabled` and stops it (5 s drain, then force-close) on
  `dtn-disabled`; the bridge's own state file (`deadmesh-state.json`
  + `deadmesh.lock`) records listening address, active flag, tier.
  `uplink failover p4 --activate-deadmesh` pins P4, polls ≤ 10 s for
  the daemon-managed bridge, and only serves in the foreground when
  no daemon manages it (the unit file's Restart=always covers that
  case). The dialer is pluggable (default direct dial); a mesh
  transport binding is a Phase 5 seam.
- **Consequence:** `cli/internal/deadmesh` (`deadmesh.go` +
  `deadmesh_test.go`); `cli` gains `deadmesh status|serve` and the
  real `--activate-deadmesh` path; `install-gateway.sh` step 8 notes
  the units are real but never enabled by hand.

## ADR-022 — Daemon /metrics endpoint on loopback, counters derived at scrape time (Phase 4)

- **Status:** Accepted (Phase 4)
- **Context:** Gate G4 needs Prometheus metrics for DTN queue depth
  and oldest-bundle age, and Phase 5 dashboards will scrape them.
  A second persisted counter file would be one more thing to keep
  consistent across the daemon/CLI crash boundary.
- **Decision:** The daemon serves `GET /metrics` on loopback only,
  default `127.0.0.1:9100` (the address rendered `prometheus.yml`
  already scrapes), configurable via `--metrics-addr` /
  `NGPFI_METRICS_ADDR`, empty disables it; the actual bound address
  is written to `<state-dir>/metrics-addr` (so tests and chaos runs
  can use ephemeral ports). Gauges: `dtn_queue_depth{class}` +
  `dtn_oldest_bundle_age_seconds`; counters `dtn_bundles_enqueued_total`
  / `dtn_bundles_flushed_total` are derived at scrape time from the
  WAL enqueue records and the delivery log — no extra persisted
  state, so a crash cannot desync them. A bind failure is logged,
  never fatal (the failover loop must not die with the metrics
  endpoint). The Phase 5 REST API is untouched.
- **Consequence:** `daemon.startMetrics` + `dtn.Store.MetricsText`;
  `docs/api/README.md` documents `/metrics` as live and the REST API
  as still Phase 5.

## ADR-023 — Controller plane is a library + in-daemon loop, inventory from the config file (Phase 5)

- **Status:** Accepted (Phase 5)
- **Context:** Gate G5 needs inventory, role assignment, health aggregation, and alerting. A separate controller process would double the deployment surface (another binary, another unit, another failure domain) for a plane whose only inputs are the config file and the daemon's own state files.
- **Decision:** The controller plane is a pure library (`cli/internal/controller`: `BuildInventory` + `ValidateRoles`, health `Aggregate`, pure alert `Evaluate`) hosted as an in-daemon loop behind `ngpfi daemon --controller` — no separate process or binary. Inventory is the config's `nodes[]` enriched (never replaced) by mesh-peer liveness; there is no node agent protocol in Phase 5.
- **Consequence:** `cli/internal/controller` + `daemon/controller.go`; `ngpfi controller inventory|health|alerts`; `config.Config` gains `SourcePath` (set by `Load`/`LoadBytes`, not part of the schema) so `generated_from` and the playbook name the real config file. `BuildInventory` is named that because Go forbids a type and a func both named `Inventory`.

## ADR-024 — REST API + embedded web UI on the daemon's existing HTTP server, no auth in Phase 5

- **Status:** Accepted (Phase 5)
- **Context:** The daemon already serves `/metrics` on a loopback `net/http` server. The Phase 5 API and UI need one address, not three listeners, and the nodes run no Node runtime.
- **Decision:** One address serves `/metrics` + `/api/v1/*` + `/` (the static SPA, embedded via `go:embed`, no Node build step, plain `fetch()` polling every 5 s, no framework/CDN/fonts). Loopback default; MGMT-VLAN bind behind the nftables rule for multi-node scrape. No token auth in Phase 5 (deferred to Phase 6); non-loopback binds are MGMT-VLAN-only, with loopback + SSH forward as the fallback. Deferred endpoints (services, logs, doctor) return 404 with the envelope, never stubs. The envelope is frozen: `{"status": "ok"|"degraded"|"error", "data": {...}, "message": "..."}`; exit-code → HTTP: 0→200, 2→422, 3→412, 4→200 + degraded.
- **Consequence:** `cli/internal/api` (12 Phase 5 endpoints + embedded `openapi.yaml`, hand-written minimal OpenAPI 3.1, pinned byte-identical to `docs/api/openapi.yaml` by test) + `cli/internal/webui`; `cmdDaemon` gains `--controller` + `--node-id` (env `NGPFI_NODE_ID`); `cmdHealth` rewritten to `controller.Aggregate`.

## ADR-025 — keepalived.conf is a rendered artifact; HA pair derived from gateway order

- **Status:** Accepted (Phase 5)
- **Context:** Gate G5(d) promotes a VRRP standby within 10 s. The keepalived config must be the real file that runs on the gateway, not a test substitution, and the HA pair must come from the deployment config without a new schema field.
- **Decision:** `ngpfi render` emits `keepalived.conf` per gateway only when a deployment has ≥2 gateways (first in config order = 100/MASTER, second = 90/BACKUP; VIP 10.20.0.1, VRID 51, advert_int 1, preempt, no `auth_pass` — VRRP auth is plaintext-equivalent, ADR-016). `keepalived.service` is installed, never enabled (ADR-010). A VRRP-multicast nftables rule (`ip protocol 112 accept` on mesh) is emitted with it. `ngpfi-ha-notify <master|backup|fault> <node-id>` writes `ha-state.json` atomically. `install-gateway.sh` step 13 installs keepalived only when the artifact exists (2-gateway deployment); package install only on a live non-`--root` run as root, otherwise it logs the manual command, never fatal.
- **Consequence:** `layers/l2-router/gateway-ha/keepalived.conf.tmpl` + `ngpfi-ha-notify.sh` (mirrored to the render templates, pinned by `TestTemplatesMatchLayers`); `apply` maps `keepalived.conf` → `/etc/keepalived/keepalived.conf` explicitly (it must NOT land under `/etc/ngpfi`); `config/examples/gateway-ha-two.yaml` is the 2-gateway fixture — `full-five-node.yaml` stays 1-gateway (its header comment claiming a gn-02 in that file is wrong; O-4). `ngpfi doctor` validates an installed `keepalived.conf` with `keepalived -t -f` when the binary exists, else structurally.

## ADR-026 — Two alert evaluators, one name set; log+file default, webhook opt-in

- **Status:** Accepted (Phase 5)
- **Context:** Alerts must fire both where Prometheus exists (the controller's Prometheus) and where it does not (a gateway running only the daemon). Two evaluators with different names/thresholds would drift and confuse triage.
- **Decision:** The in-daemon evaluator (`alerts.json` + `ngpfi.log` + optional `NGPFI_ALERT_WEBHOOK`) and the rendered Prometheus rules share names, thresholds, and `for` durations (8 rules: GatewayDown, UplinkTierDown, AllUplinksDown, DTNBacklogHigh, DTNOldestBundleStale, DeadmeshActiveWhileUplinkUp, HAPromotion, OptimizerNoCandidates). `GatewayDown` is Prometheus-only by nature (only Prometheus can see a gateway that stopped scraping). The webhook is opt-in via env, posts only when the firing set changes, 5 s timeout, best-effort, never fatal, no retries, no auth headers; the URL is never logged. No Alertmanager in Phase 5. The controller loop seeds `firstSeen` from the previous `alerts.json` on restart so a restart does not reset `for` clocks.
- **Consequence:** `controller.Evaluate` (pure) + `daemon/controller.go` (loop); `alerts.json` written only on change; transitions logged to `ngpfi.log` layer `l6-controller`.

## ADR-027 — New metrics use the `ngpfi_` prefix; DTN `dtn_*` names are frozen

- **Status:** Accepted (Phase 5)
- **Context:** The Phase 0 renderer wrote placeholder alert rules referencing `ngpfi_uplink_healthy` (which did not exist) and `ngpfi_dtn_queue_depth` (which never existed — the DTN gauge is `dtn_queue_depth`). Dashboards built on invented names show empty panels.
- **Decision:** All new metrics use the exact `ngpfi_*` names (`ngpfi_uplink_healthy/active/latency_ms/transitions_total`, `ngpfi_p1_source_info`, `ngpfi_optimizer_score/selected/candidates/enabled`, `ngpfi_mesh_peers/peer_tq`, `ngpfi_deadmesh_active`, `ngpfi_ha_master`, `ngpfi_alerts_firing`); the frozen DTN `dtn_*` names are kept, and the renderer's placeholder references are corrected to `dtn_queue_depth`. Ineligible/portal optimizer candidates report score 0, not their raw score; latency −1 is omitted; a missing `ha-state.json` omits `ngpfi_ha_master`, never a fake 0. A DTN-store-nil `/metrics` returns 200 with the non-DTN metrics + a `# ngpfi: dtn store unavailable` comment, not 503.
- **Consequence:** `daemon/metrics.go` `collectMetrics`; the §4 allow-list is enforced by tests in the render, doctor, and chaos suites (`metricTokens` strips label selectors and grouping clauses so label names are not mistaken for metrics).

## ADR-028 — Grafana dashboards are rendered JSON + provisioning; Prometheus scrapes over MGMT

- **Status:** Accepted (Phase 5)
- **Context:** Dashboards must be importable JSON that queries only metrics that exist, and Prometheus must scrape gateways that are not the controller. A `localhost:9100` scrape target on the controller cannot reach a gateway.
- **Decision:** Two real dashboards replace the 3-panel stub: `grafana/ngpfi-uplink.json` (UID `ngpfi-uplink`, 10 panels) and `grafana/ngpfi-dtn-deadmesh.json` (UID `ngpfi-dtn`, 8 panels), emitted verbatim with no `#` header (a `#` line would break JSON importability; provenance lives in each file's `description` field). Datasource UID `ngpfi-prom`. Prometheus runs on the controller and scrapes gateways over the MGMT VLAN at `<mgmt-ip>:9100`, loopback otherwise. Per-node mgmt IP rule: `MgmtIP(cfg, n)` = 1 + index of n in `cfg.Nodes` into the mgmt subnet (gn-01 first → 10.20.99.1, the same address the gateway UCI bundle already uses via its firstHost rule, so single-gateway deployments see no change). Dashboard legends use the `$label` format, not `{{ssid}}` (a `{{…}}` legend would trip the render test's no-unsubstituted-`{{` assertion). Grafana/Prometheus packages are installed by the operator — Phase 5 ships config only (O-3).
- **Consequence:** dashboards canonical in `layers/l6-controller/grafana/`, mirrored to the render templates, embedded via `go:embed`; `controllerArtifacts` emits inventory, playbook, dashboards, alert rules, and the controller nftables rules (default-deny, 9100/tcp + 22/tcp from the MGMT subnet only). The gateway UCI's `firstHost` rule is NOT changed (out of scope; Phase 6 cleanup).

## ADR-029 — Health aggregation reports only what it can observe

- **Status:** Accepted (Phase 5)
- **Context:** There is no agent protocol in Phase 5: the controller cannot ask a remote node how it feels. Inventing health for remote nodes would make `ngpfi health` lie.
- **Decision:** Health is aggregated from local state files + mesh peers only. The local node comes from probe-state (stale if older than 3× the probe interval, degraded on P4, `ok` otherwise); remote nodes come from mesh peers only, else `unreachable (no agent protocol — Phase 6)`, never invented as healthy. Overall is `degraded` on P4, stale state, an unreachable node, a firing critical alert, or deadmesh active while the tier is not P4. `ngpfi health` reads state files directly (no daemon needed); exit 0 ok / 4 degraded / 3 only when unprovisioned (no config and no state files at all). No invented staleness threshold for remote nodes: `last_seen` + age are reported, the mesh peer prune (5 s OGM purge in the sim, 2 min CLI read window) is the only expiry.
- **Consequence:** `controller.Aggregate`; `cmdHealth` rewritten; `ngpfi health` showing `unreachable` for a mesh node is expected without an agent protocol (documented in troubleshooting).

## ADR-030 — LoRa hub re-pairs after an endpoint restart; responder outlives the initiator's retries (Phase 5)

- **Status:** Accepted (Phase 5)
- **Context:** The Reticulum handshake failed 4 times in 7 runs on 2026-12-06 with the same shape: the link established, one handshake packet crossed, the responder echoed, the echo never arrived, and the initiator's 5 retries all failed. Diagnosis found three compounding harness flaws. (1) The LoRa hub accepted exactly two endpoint connections and then never accepted again: a single transient endpoint exit (RNS restarts its pipe subprocess on exit) orphaned the link permanently — respawned endpoints sat in the listen backlog until connects were refused ("hub not reachable"). (2) The endpoint died on a full send buffer: `sendall` on a non-blocking socket raises BlockingIOError, which the old code treated as fatal. (3) The responder exited 10 s after its first echo while the initiator waits up to 90 s for an echo on a link RNS already closed, so the initiator's retries (~35 s cycle) arrived at a dead peer.
- **Decision:** The hub accepts pairs in a loop: a dead pump tears the pair down, both sockets close so the surviving endpoint exits promptly and RNS respawns it, and a fresh pair is accepted (RNS links retry on timeout, so the handshake recovers). The endpoint sends through a wait-for-writability loop (30 s deadline, then exit and let RNS respawn) and logs its exit reason with a timestamp instead of dying silently. The responder exits only after 75 s with no link packet (longer than one initiator retry cycle), so a retry always finds a live peer that re-echoes. The initiator's echo wait wakes at once when its link closes instead of burning the full 90 s on a dead link (with a stale-close guard: only the current link's close counts).
- **Consequence:** `sim/mesh-simulator/lora_bridge.py` (hub re-pairing, `_send_all`, exit logging) and `tests/e2e/reticulum_node.py` (responder quiet period, echo wait on link close, peer recording on link establishment). After these fixes the handshake passed 3/3 consecutive runs (echo RTTs 5.5–6.9 s). These are test-harness fixes only; no product code changed.

## ADR-031 — API token auth: bearer token from the environment, health + spec exempt (Phase 6)

- **Status:** Accepted (Phase 6)
- **Context:** The Phase 5 API is unauthenticated on a loopback-by-default server. A non-loopback bind (MGMT VLAN, multi-node scrape) exposes it to the mesh, and the Phase 5 fallback — loopback + SSH forward — is not a control. The token must not be stored anywhere: no config key, no secret file, no rendered artifact.
- **Decision:** `NGPFI_API_TOKEN` on the daemon process enables bearer auth. With a token set, every endpoint except `GET /api/v1/health` (liveness) and `GET /api/v1/openapi.yaml` (public spec) requires `Authorization: Bearer <token>` (constant-time compare, 401 otherwise). Without a token the API is loopback-only by default and the daemon logs a warning on a non-loopback bind. The token is never logged, never rendered, never returned; the web UI sends it from `localStorage` when present and ships none. Rotation is a daemon restart with a new value — there is no token file and no recovery path.
- **Consequence:** `cli/internal/api` auth middleware + `daemon.APIToken` (from env, never logged); `docs/api/openapi.yaml` documents the scheme; `docs/security-model.md` records the key-handling rules. A lost token is unrecoverable by design (troubleshooting entry 47).

## ADR-032 — Services/logs/doctor API rows are read-only; service mutations stay CLI-only (Phase 6)

- **Status:** Accepted (Phase 6)
- **Context:** The Phase 5 deferred rows (services, logs, doctor) were 404. Completing them as full remote-control endpoints would turn the daemon into a privileged remote executor: starting/stopping services from an HTTP call is a different trust decision from reading state, and the threat model has no such endpoint.
- **Decision:** `GET /api/v1/services` (the same list `ngpfi services list` returns), `GET /api/v1/logs?layer=L4`, and `GET /api/v1/doctor` are live, read-only endpoints. `POST /api/v1/services/{name}/start|stop` answer 404 with the envelope — service mutations stay CLI-only (`ngpfi services start|stop`). There is no remote-execution endpoint anywhere in the API, and none is planned.
- **Consequence:** `cli/internal/api` handlers (`handleServices`, `handleLogs`, `handleDoctor`); `docs/api/README.md` and `docs/architecture.md` updated; troubleshooting entry 48.

## ADR-033 — Alert webhook bearer token (Phase 6)

- **Status:** Accepted (Phase 6)
- **Context:** The Phase 5 webhook (`NGPFI_ALERT_WEBHOOK`) posts with no auth headers (ADR-026). An unauthenticated webhook POST is forgeable by anyone who can reach the receiver, and a token in the URL would leak into logs.
- **Decision:** `NGPFI_ALERT_WEBHOOK_TOKEN`, when set, is sent as an `Authorization: Bearer <token>` header on the change-only POST. The token value and the URL are never logged. A webhook URL carrying a secret token in its query string remains an operator error the code cannot fix — the secret belongs in the header, not the URL.
- **Consequence:** `daemon/controller.go` `postWebhook`; `docs/operations-runbook.md` webhook procedure updated; `docs/security-model.md` key handling.

## ADR-034 — Toolchain upgrade: Go 1.27.4 (Phase 6)

- **Status:** Accepted (Phase 6)
- **Context:** `govulncheck` on the Phase 5 toolchain (Go 1.23.0) reported 45 reachable stdlib vulnerabilities; 1.23.12 still carried 37, fixed only in 1.24.9+. Shipping a release on a toolchain with known reachable stdlib vulns fails the Phase 6 dependency-audit gate.
- **Decision:** Upgrade the build/test/CI toolchain to Go 1.27.4 (local toolchain at `~/workspace/.tools/go`, CI `setup-go` 1.27.4 in both workflows). `govulncheck` is clean on 1.27.4. The old 1.23.0/1.23.12 toolchains were removed so a stale `go` cannot be picked up by accident.
- **Consequence:** `Makefile` pinned-toolchain comment, `.github/workflows/ci.yml` + `release.yml` `go-version: "1.27.4"`, `docs/deployment-guide.md` + README prerequisites. The `go.mod` `go` directive was raised with the toolchain; vendored deps are unchanged.

## ADR-035 — Release signing: releaser-owned GPG key, never generated in-repo (Phase 6)

- **Status:** Accepted (Phase 6)
- **Context:** Gate G6 requires signed amd64/arm64 release artifacts. A signing key generated by the build agent would be a key the releaser never chose and cannot be shown to own; generating identities for the user is a hard boundary (ADR-006: no release signing keys in-repo).
- **Decision:** `make release` produces checksummed artifacts only. `make release-sign` signs them with the releaser's own GPG key, supplied at signing time (`GPG_KEYID=<key id> GNUPGHOME=<gnupg home> make release-sign` — one line, documented in `SIGNING.md`); it creates `SHA256SUMS.asc` + per-tarball `.asc` files. With no `GPG_KEYID` it exits 2 and prints the releaser step — signing is never faked. The signing/verification plumbing is tested with a throwaway ed25519 key in a temp `GNUPGHOME` under `/tmp` (deleted by trap, never shipped) in `tests/integration/release-sign.sh`. Until a releaser signs, a release is checksummed-but-unsigned and the G6 gate reports PASS-except-signing, not a full PASS on the signed-release box.
- **Consequence:** `Makefile` `release-sign` target + `SIGNING.md` + `tests/integration/release-sign.sh`; `docs/deployment-guide.md` release-install section; the final report states the unsigned status plainly.

## ADR-036 — Phase 6 doc verification: docs are corrected to the built system, not the plan (Phase 6)

- **Status:** Accepted (Phase 6)
- **Context:** By Phase 5 the docs had drifted from the build: three documents promised an agent protocol "in Phase 6" that was never scoped, `docs/security-model.md` was still a Phase 0 scope stub, the README called two built installers "Phase 0 preflight stubs", and `docs/legal-compliance.md` claimed a printed startup banner that does not exist (the reminder is a rendered `jurisdiction-note.txt` under `/etc/ngpfi/`). A doc that promises unbuilt work is a failed gate, not a stale sentence.
- **Decision:** The Phase 6 docs pass corrects every such sentence to the built system and rewords the agent-protocol claim everywhere it appears — docs (`docs/architecture.md`, `docs/operations-runbook.md`, `docs/troubleshooting.md` entry 46), and the one runtime string that carried it (`cli/internal/controller/health.go`: "no mesh evidence (no agent protocol built)"). No agent protocol exists in any phase; remote-node health comes from mesh peers only (ADR-029). Where a mitigation is partial, the doc says so: no IDS is implemented (the spec diagram shows one), and DoS mitigation is connection tracking only — no rate-limit rules are rendered. `docs/security-model.md` is rewritten from the stub to the as-built threat model, trust boundaries, key handling, and audit checklist.
- **Consequence:** All eight §10 docs + README + `docs/api/README.md` verified against the built system at Gate G6; the stale-claim fix is covered by `make test` (the health-detail assertion still passes on the reworded string).

## ADR-037 — Gate G6 coverage repair: CLI tests to the §11 bar, and a real `logs --layer` bug (Phase 6)

- **Status:** Accepted (Phase 6)
- **Context:** The first full Gate G6 run passed 28 of 29 checks and failed exactly one: `cli/internal/cli` statement coverage was 62.8% against the §11 >= 80% bar (failover 92.0%, render 92.0% were already green). The CLI command surface grew through Phases 2–5 (optimizer, mesh, DTN, deadmesh, services, logs, controller, daemon) faster than its unit tests. Writing the missing tests exposed a real product bug: `logs --layer` matched only `layer=<name>` text and `[<name>]` bracketed lines, so it silently missed the daemon's own structured JSON log lines (`{"layer":"l4-uplink",...}` written by `appendDaemonEvent`) — the layer filter did not work on the log stream it was built to filter.
- **Decision:** (1) Add `cli/internal/cli/cli_phase6_test.go` (31 tests): every command handler exercised end to end through `Execute()` with real state files in a temp state dir (optimizer status + portal-clear via a local httptest injector, mesh peers incl. Reticulum-only and all-pruned, DTN enqueue `--payload-file` + text queue, deadmesh status/serve refusals, services list with a real config, logs with a 60-line file + follow, doctor/controller/health with real configs and state, uplink status with probe + optimizer state, activate-deadmesh daemon-managed path, daemon flag/env validation, role re-validation refusal). The blocking serve loops (`dtn serve`, `deadmesh serve`, `logs -f`, `uplink failover p4 --activate-deadmesh` foreground) run in a goroutine and are stopped with SIGTERM to the test process after a readiness signal — the command's `signal.NotifyContext` catches it; a settle sleep after readiness closes the registration race. No `t.Skip` anywhere. (2) Fix the filter in `cli/internal/cli/cli.go`: one `lineHasLayer` helper used by `cmdLogs`, `cmdLogsFollow`, and `filterLogLines`, matching all three line forms (`layer=`, `[ ]`, and JSON `"layer":"..."`). No behaviour change for the two forms that already worked.
- **Consequence:** `cli/internal/cli` 87.4%, failover 92.0%, render 92.0% — all three §11 packages >= 80% at Gate G6. `logs --layer` now matches daemon-written JSON lines; covered by `TestFilterLogLines` (all three forms) and `TestLogsWithFile` (JSON lines in the log). The serve-loop tests take ~25 s total (the activate-deadmesh foreground path waits out its 10 s daemon poll); that is the honest cost of covering those loops and is acceptable in `make test`.

## ADR-038 — Responder outlives the initiator's full retry budget; orchestrator reaps it (Phase 6; supersedes ADR-030's 75 s quiet period in part)

- **Status:** Accepted (Phase 6)
- **Context:** Gate G6's e2e failed twice in a row with the exact shape ADR-030 had diagnosed in Phase 5 (link established, one handshake packet crossed, responder echoed, echo never arrived, initiator's 5 retries all failed) — after ADR-030's fixes had passed 3/3. Evidence from both G6 runs (hub stats: 38 frames, 33 forwarded, 5 dropped; RNS link-timeout math in the installed RNS 1.6.x: an ACTIVE link survives 720 s of silence, so the link did not time out on its own): the initiator waited the full 90 s echo wait on a handshake/echo packet the hub's 5% loss had dropped, while the responder's 75 s quiet clock — shorter than ONE failed retry cycle (60 s link wait + 90 s echo wait) — fired first. The responder exited, the hub tore the pair down (ADR-030 behaviour), the initiator's link closed, and attempts 3–5 found no peer. ADR-030's "75 s > one retry cycle (~35 s)" premise was wrong for the as-built initiator: a cycle is up to 150 s, and link-establishment waits do not refresh the responder's clock (only data packets on an established link do).
- **Decision:** (1) The responder's quiet period is 240 s (longer than a full failed cycle, still inside the 300 s deadline), and a link establishment refreshes the quiet clock as well as a data packet — a new link means the initiator is still actively retrying. (2) The orchestrator (`tests/e2e/mesh-reticulum-handshake.py`) no longer waits for the responder's natural exit: once the initiator exits (0 or 1) it terminates the responder and judges it on its result file, which the responder writes on every echo — so the 240 s linger costs nothing on the success path (a successful run now takes ~1–2 min instead of ~5). The responder's own exit code is no longer asserted; the "responder echoed" check reads the result file. No product code changed; both files are test harness.
- **Consequence:** The handshake must pass repeatedly, not once: verified 3/3 consecutive standalone runs plus a full `make e2e` at Gate G6 (recorded in the G6 log). The residual risk is honest: a single handshake packet is fire-and-forget, so a run can still burn attempts on hub loss — but with a live responder each of the 5 attempts is a real trial, and the responder can no longer exit underneath them.
