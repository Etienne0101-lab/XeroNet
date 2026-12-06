# Changelog — NGP-FI

All notable changes. Format: Keep a Changelog. Versions: `vMAJOR.MINOR.PATCH`
once the first release ships; Phase 0–5 use `0.N.0-phaseN` pre-release tags.

## [Unreleased]

## [0.7.0-phase6] — 2026-12-06
### Added
- API token auth (ADR-031): `NGPFI_API_TOKEN` on the daemon enables
  bearer auth — every endpoint except `GET /api/v1/health` and
  `GET /api/v1/openapi.yaml` requires `Authorization: Bearer
  <token>` (constant-time compare, 401 otherwise); without a token
  the API is loopback-only by default with a startup warning on a
  non-loopback bind. Token never logged, rendered, or returned.
- Read-only services/logs/doctor API rows (ADR-032):
  `GET /api/v1/services`, `GET /api/v1/logs`, `GET /api/v1/doctor`
  are live; `POST /api/v1/services/{name}/start|stop` answer 404 —
  service mutations stay CLI-only. No remote-execution endpoint.
- Webhook bearer token (ADR-033): `NGPFI_ALERT_WEBHOOK_TOKEN` sent
  as an `Authorization: Bearer` header on the change-only alert
  webhook POST; token value and URL never logged.
- Release signing (ADR-035): `make release-sign` signs the
  checksummed amd64/arm64 artifacts with the releaser's own GPG key
  (`GPG_KEYID` + `GNUPGHOME`, one line — see `SIGNING.md`); no key
  is generated, stored, or shipped. `tests/integration/release-sign.sh`
  proves the flow with a throwaway key (temp GNUPGHOME, deleted by
  trap); no-key run exits 2 with the releaser step. Until a releaser
  signs, artifacts are checksummed-but-unsigned.
- Fresh-install smoke test (`tests/integration/fresh-install.sh`):
  the release bundle installs into a clean root — all 4 installers
  run, the binary reports `0.7.0-phase6`, validates the bundled
  configs, renders deterministically. Honest scope: clean-root test,
  no full VM in this sandbox (stated in the test header).
- `docs/security-model.md` rewritten from the Phase 0 scope stub to
  the as-built threat model, trust boundaries, key handling, and
  audit checklist (ADR-036). All eight §10 docs + README verified
  against the built system; stale claims corrected (no agent
  protocol in any phase; no IDS; DoS mitigation is connection
  tracking only; the jurisdiction reminder is a rendered
  `jurisdiction-note.txt` under `/etc/ngpfi/`, not a printed
  banner).
### Changed
- Toolchain upgraded to Go 1.27.4 (ADR-034): `govulncheck` clean;
  Go 1.23.0 carried 45 reachable stdlib vulns. CI pins 1.27.4 in
  both workflows.
- `cli/internal/version` default is now `0.7.0-phase6-dev`
  (release builds stamp `0.7.0-phase6` via `-ldflags`).
- `ngpfi health` remote-node detail reworded from "no agent
  protocol — Phase 6" to "no agent protocol built" (ADR-036);
  the controller test assertion still passes on the new string.
### Fixed
- `docs/api/openapi.yaml`: pre-existing invalid YAML at line 103
  fixed; spec is 0.7.0-phase6 and pinned byte-identical to the
  handler spec by test.
- `tests/integration/fresh-install.sh`: VERSION-extraction bug
  fixed (the `awk -F' ?= ?'` parse silently produced nothing;
  replaced with a `sed` extraction).
- `ngpfi logs --layer` silently missed the daemon's own structured
  JSON log lines (`{"layer":"l4-uplink",...}`): the filter matched
  only `layer=<name>` text and `[<name>]` bracketed lines (ADR-037).
  One `lineHasLayer` helper now matches all three forms, used by
  `cmdLogs`, `cmdLogsFollow`, and `filterLogLines`.
- Gate G6 coverage (ADR-037): `cli/internal/cli` was 62.8% against
  the §11 >= 80% bar. Added `cli/internal/cli/cli_phase6_test.go`
  (31 tests, no `t.Skip`) — every command handler through
  `Execute()` with real state files, including the blocking serve
  loops run in a goroutine and stopped with SIGTERM. Coverage is
  now cli 87.4%, failover 92.0%, render 92.0%.

## [0.6.0-phase5] — 2026-12-06
### Added
- Controller plane (`cli/internal/controller` + in-daemon `--controller`
  loop, ADR-023/029): inventory from the config file's nodes, role
  validation (≤1 controller, 1–2 gateways, HA pair = first two gateways
  in config order), health aggregation from probe/optimizer/DTN/
  deadmesh/HA state files + mesh peers (no agent protocol — remote
  nodes without mesh evidence report `unreachable (no agent protocol —
  Phase 6)`, never invented as healthy), `ngpfi health` upgraded from
  the unknown stub (exit 0 ok / 4 degraded / 3 only when
  unprovisioned), `ngpfi controller inventory|health|alerts`.
  `config.Config` gains `SourcePath` (set by `Load`/`LoadBytes`, not
  part of the schema) so `generated_from` and the playbook name the
  real config file.
- REST API + web UI (ADR-024): `GET /api/v1/version|health|uplink/
  status|mesh/peers|dtn/queue|optimizer/status|deadmesh/status|alerts|
  controller/inventory|ha/status`, `POST /api/v1/uplink/failover|dtn/
  flush`, served by the daemon's existing net/http server (same
  address as /metrics, loopback default); minimal static SPA
  (`cli/internal/webui`, embedded via `go:embed`, no Node/build step)
  at `/`. Services/logs/doctor endpoints DEFERRED to Phase 6 (404,
  not stubbed). `docs/api/openapi.yaml` added (hand-written minimal
  OpenAPI 3.1, exact shapes only, pinned byte-identical to the
  handler spec by test).
- Metrics (ADR-027): `ngpfi_uplink_healthy/active/latency_ms/
  transitions_total`, `ngpfi_p1_source_info`, `ngpfi_optimizer_score/
  selected/candidates/enabled`, `ngpfi_mesh_peers/peer_tq`,
  `ngpfi_deadmesh_active`, `ngpfi_ha_master`, `ngpfi_alerts_firing`
  on the existing /metrics endpoint (DTN `dtn_*` names unchanged;
  DTN-store-nil now returns 200 with non-DTN metrics instead of 503).
- Grafana dashboards (ADR-028): rendered `grafana/ngpfi-uplink.json`
  (10 panels: per-tier health/latency, P1 source, optimizer scores
  vs DePIN reference 70, HA master) + `grafana/ngpfi-dtn-deadmesh.
  json` (8 panels: DTN depth/age, enqueued/flushed rates, deadmesh,
  firing alerts) + provisioning files; Prometheus scrape over the
  MGMT VLAN (`<mgmt-ip>:9100`) in controller deployments, loopback
  otherwise. Per-node mgmt IP rule: `MgmtIP(cfg, n)` = 1 + index of
  n in `cfg.Nodes` into the mgmt subnet (gn-01 first → 10.20.99.1,
  the same address the gateway UCI bundle already uses via its
  firstHost rule, so single-gateway deployments see no change).
  Dashboard legends use the `$label` format — a `{{ssid}}` legend
  would trip the render test's no-unsubstituted-`{{` assertion.
- Alert rules (ADR-026): real `alert-rules.yml` — GatewayDown,
  UplinkTierDown, AllUplinksDown, DTNBacklogHigh,
  DTNOldestBundleStale, DeadmeshActiveWhileUplinkUp, HAPromotion,
  OptimizerNoCandidates; in-daemon evaluator (`alerts.json` +
  `ngpfi.log` + optional `NGPFI_ALERT_WEBHOOK`) mirrors the same
  names/thresholds except GatewayDown (Prometheus-only).
- Gateway HA (ADR-025): `ngpfi render` emits real `keepalived.conf`
  per gateway in HA deployments (VIP 10.20.0.1, VRID 51, 100/90,
  preempt, no auth_pass) + `keepalived.service` (installed-not-
  enabled) + VRRP multicast nftables rule; `ngpfi-ha-notify` script
  writes `ha-state.json`; `install-gateway.sh` keepalived step
  (step 13). New example `config/examples/gateway-ha-two.yaml` is
  the 2-gateway fixture for the HA gate — `full-five-node.yaml`
  stays 1-gateway (its header comment claiming a gn-02 in that file
  is wrong; O-4).
- `install-controller.sh` (Phase 5): artifact install, Grafana
  provisioning, alert-rules install + `promtool check rules` when
  available, `ngpfi-controller.service` (installed, never enabled —
  ADR-010). `ngpfi doctor` gains controller checks (inventory,
  dashboards, alert-rules expr allow-list, API reachability,
  keepalived config — all Info when absent, never Fail on a
  non-controller node).
- Tests: `tests/chaos/controller-five-node.py` (G5-a),
  `tests/chaos/gateway-loss-alert.py` (G5-c),
  `tests/chaos/ha-promotion.py` now a hard 10 s gate (G5-d) with
  the real-keepalived ladder + sandbox caveat,
  `tests/e2e/controller-api.py`.
### Fixed
- Rendered `alert-rules.yml` no longer references the non-existent
  metrics `ngpfi_uplink_healthy` (now created) and
  `ngpfi_dtn_queue_depth` (corrected to `dtn_queue_depth`);
  `grafana-dashboard.json` stub replaced by two real dashboards;
  `playbook.yml` no longer contains literal `{{ config }}` text.
- `install-controller.sh` dry-run no longer writes files (the
  Grafana provisioning heredocs wrote `.tmp` files in dry-run);
  the render/install step is skipped with a log line in dry-run.
- `tests/e2e/reticulum_node.py`: the link destination is now
  recorded as a peer on link establishment, and peers are persisted
  on every announce — the initiator previously wrote no
  `reticulum-peers.json` when the responder's announce was lost to
  LoRa frame loss, so `ngpfi mesh peers` returned degraded after a
  successful handshake.
- Reticulum handshake flakiness (4 failures in 7 runs, 2026-12-06):
  the LoRa hub accepted exactly two endpoint connections and then
  never accepted again, so a single transient endpoint exit
  orphaned the link permanently (respawned endpoints sat in the
  listen backlog until connects were refused); the hub now
  re-pairs — a dead side tears the pair down, both sockets close,
  and a fresh pair is accepted (ADR-030). The endpoint no longer
  dies on a full send buffer (`sendall` on a non-blocking socket
  raises BlockingIOError — now a wait-for-writability send loop
  with a 30 s deadline) and logs its exit reason with a timestamp.
  The responder no longer exits 10 s after its first echo — it
  exits after 75 s with no link packet, so the initiator's retries
  (one per ~35 s cycle) always find a live peer that re-echoes.
  The initiator's echo wait now wakes at once when the link closes
  instead of burning the full 90 s on a dead link. After these
  fixes the handshake passed 3/3 consecutive runs (RTTs 5.5–6.9 s).
- `tests/chaos/gateway-loss-alert.py`: taking down the four uplink
  providers is not enough to kill P1 when the optimizer has
  attached it to nycwifi — the test now also takes down all three
  emulated Wi-Fi networks.

## [0.5.0-phase4] — 2026-12-06
### Added
- DTN Bundle Protocol v7 queue service (`cli/internal/dtn`):
  append-only JSON-lines WAL (`dtn/wal.log`, fsync on every record)
  + opaque payload files (`dtn/payloads/<id>.bin`) + snapshot
  (`dtn-queue.json`, Phase 3 format extended with `priority`/`seq`)
  + flock + delivery audit log (`dtn-deliveries.jsonl`). Enqueue
  order payload → WAL → snapshot; replay stops at the first torn WAL
  line and truncates it (kill -9 recovery); no WAL → snapshot load
  (Phase 3 `{"bundles":[]}` loads empty, missing priority reads as
  bulk); orphan payloads reaped on open; compaction past 512 WAL
  lines. Delivery is at-least-once (Send, then dequeue record).
  Priority classes interactive > bulk > background, strict, FIFO
  within a class by sequence; flush stops at the first transport
  error. BPv7 subset per ADR-020: bundle model, persistent queue,
  priority scheduling, flush ordering, delivery log, metrics are
  implemented; CBOR wire encoding, custody transfer,
  fragmentation/reassembly, expiry, Reticulum/LoRa carriage, and
  automatic capture of failed IP traffic are deferred and never
  claimed as done. `Transport` + `SinkTransport` is the wire seam.
- Deadmesh SOCKS5 bridge (`cli/internal/deadmesh`, ADR-021): minimal
  RFC 1928, no-auth, CONNECT-only (other commands → 0x07; UDP
  ASSOCIATE → 0x07), ATYP 0x01/0x03/0x04, 10 s dial timeout.
  Policy enforced in code: `Start` returns `ErrNotP4` unless the
  active tier is P4; `deadmesh serve` refuses (exit 3) unless the
  failover state says P4. Pluggable `Dialer` (mesh binding is a
  Phase 5 seam). State file `deadmesh-state.json` + `deadmesh.lock`.
- Daemon integration (ADR-019/021/022): opens the DTN store at
  startup (logs recovered depth), serves `GET /metrics` on loopback
  (default `127.0.0.1:9100`, configurable, `""` disables; actual
  address in `metrics-addr`), starts the deadmesh bridge on
  `dtn-enabled` and stops it (5 s drain) on `dtn-disabled`, runs the
  DTN hook (`NGPFI_DTN_HOOK` → `/usr/local/lib/ngpfi/dtn-hook.sh` →
  inline file-op fallback with warning), flushes the queue
  immediately on uplink-up and on the timer / flush-requested marker
  (never on P4). `ngpfi daemon` gains `--metrics-addr`,
  `--deadmesh-listen`, `--flush-interval`.
- CLI: `dtn queue [--json]` (missing store = empty queue, exit 0;
  corrupt snapshot with no WAL = exit 1), `dtn enqueue
  --destination … --priority … (--payload … | --payload-file …)`,
  `dtn flush`, `dtn serve` (`dtn --daemon` kept as alias; never
  auto-flushes without a `failover-state.json`), `deadmesh
  status|serve`, and the real `uplink failover p4 --activate-deadmesh`
  path (pins P4, polls ≤ 10 s for the daemon-managed bridge,
  foreground fallback only when no daemon manages it).
- `overlay.DTNBundle` gains `priority`/`seq`; `ValidateDTNQueue`
  validates priority + duplicate ids. Rendered `dtn-queue.service`
  now starts `ngpfi dtn serve` (still installed, never enabled —
  ADR-010). `install-gateway.sh` installs the DTN hook script to
  `/usr/local/lib/ngpfi/dtn-hook.sh` (0755, copy-if-changed).
- Prometheus metrics (ADR-022): `dtn_queue_depth{class}` +
  `dtn_oldest_bundle_age_seconds` gauges, `dtn_bundles_enqueued_total`
  / `dtn_bundles_flushed_total` counters derived at scrape time from
  the WAL and the delivery log.
- Chaos tests: `tests/chaos/dtn-deadmesh.py` (queue on P4, bridge
  inactive on P1–P3 / active on P4 / drained on recovery, flush in
  priority order, /metrics) and `tests/chaos/dtn-reboot.py` (real
  kill -9 with the queue intact, evidence artifact
  `tests/chaos/dtn-reboot-<timestamp>.md`); `chaos_lib.py` gains
  ephemeral deadmesh/metrics ports, `extra_env`, daemon kill9/
  restart, `dtn_queue()` / `deliveries()` / `metrics_text()` /
  `deadmesh_state()` / `tcp_connectable()`.

## [0.4.0-phase3] — 2026-12-05
### Added
- L1 mesh/radio: HaLow + BATMAN-adv bring-up as real configs
  (`halow.conf` with `iw` mesh-point join + per-node mesh IP,
  `batman-adv.conf` as the real `batctl` command set,
  `gate-advertisement.conf` — any MBN with an uplink advertises
  Internet reachability, `batctl gw_mode server`; without one it runs
  `gw_mode off` — and `mesh-up.sh`, the operator bring-up script).
  LoRa + Meshtastic + Reticulum transport config as real configs
  (`meshtastic-channel.yaml`, real export shape, LONG_FAST / US, PSK
  by secret-file path only; `reticulum.conf`, a real RNS config file
  with a LoRa PipeInterface + a Mesh UDP Interface over `bat0:4242`).
  Reticulum, BATMAN-adv, and Meshtastic are integrated, never
  reimplemented (ADR-014).
- `install-mbn.sh` is now a full MBN provisioner: HaLow HAT +
  BATMAN-adv (validated against the batctl grammar), LoRa HAT +
  Meshtastic (channel validated, PSK substitution from the 0600
  secrets file), Reticulum transport + identity (config installed to
  `/etc/reticulum/config`, identity generated once with the real
  `rnid -g`, stored 0600, never logged; deferred to first boot with a
  plain log line when no Reticulum tooling is present), LoRa serial
  bridge install, rnsd unit installed but NOT enabled (ADR-010).
  Idempotent; `--dry-run` output byte-identical; covered by the
  installer idempotency test (layer 2, with a 0600 identity assertion
  when `rnid` is on PATH).
- L5 overlay (`cli/internal/overlay` + `layers/l5-overlay/`):
  Reticulum overlay integration, raw WireGuard (`overlay/wg0.conf`,
  `@WG_PRIVATE_KEY@` placeholder, overlay /32s from the top of the
  mesh /16), Tailscale (`overlay/tailscale-up.sh`, authkey by 0600
  secret file, `--advertise-routes=<mesh subnet>`), ZeroTier
  (`overlay/zerotier-join.sh`, 16-hex network-id placeholder), and
  DTN hooks only (hook table `p4-enter`/`uplink-up`/`p4-leave` on
  `dtn-queue.json` + `dtn-hook.sh` — the DTN daemon itself is Phase 4,
  not built here). No key material is ever rendered; no paid
  dependency (Tailscale free tier or headscale, ZeroTier free tier).
  Installers install + validate, never activate (ADR-010, ADR-015).
  `install-gateway.sh` gains step 10 (overlay artifact validation +
  operator steps).
- `ngpfi mesh peers` (and `--json`) is real: it merges the BATMAN-adv
  originator table (`mesh-peers.json`) with the Reticulum peer table
  (`reticulum-peers.json`), prunes on OGM purge semantics, and
  converges after a node removal (removed node disappears, remaining
  mesh stays connected).
- Mesh sim (`sim/mesh-simulator/mesh_sim.py` — OGM engine: 1 s
  interval, 5 s purge, TQ decay, liveness vs routing kept separate)
  + LoRa bridge (`lora_bridge.py` — PipeInterface hub applying the
  §9 LoRa model at the documented floor: 1 s, 5% loss, 1 kbps) and
  HA sim (`sim/ha-simulator/keepalived_sim.py` — VRRP model per RFC
  3768, master-down interval 3×advert_int + skew, preempt on).
  Topologies extended: `three-node-mesh` (mbn-03 + `x-ngpfi-mesh`
  section) and `gateway-ha` (`x-ngpfi-ha`, virtual IP 10.20.0.1,
  VRID 51, gn-01 priority 100 MASTER / gn-02 priority 90 BACKUP).
- Tests: `tests/chaos/mesh-chaos.py` (Gate G3 a/c/d — formation,
  mid-test node removal, HaLow radio-loss → LoRa takeover),
  `tests/chaos/ha-promotion.py` (renders + validates keepalived.conf,
  kills MASTER, measures promotion wall-clock against the 10 s G5
  target — measured and reported honestly in Phase 3, re-verified in
  Phase 5 per ADR-016), `tests/e2e/mesh-reticulum-handshake.py`
  (Gate G3 b — a REAL Reticulum handshake across the LoRa emulator
  with real identities/configs, measured RTT; skips plainly with exit
  2 when the RNS venv cannot be provisioned, never faked), and
  `tests/e2e/mesh-adapter.py` (proves the config-only hardware swap:
  RNS's own parser, real Meshtastic protobufs, batctl grammar,
  `sh -n` on mesh-up.sh). `make sim` / `make chaos` / `make e2e`
  wired to all of the above.
### Fixed (gate verification, 2026-12-06)
- LoRa bridge HDLC re-framing (ADR-017): the hub re-adds the opening
  FLAG per forwarded frame. RNS shares one FLAG between consecutive
  frames and its decoder drops a frame without an opening FLAG, so
  the receiver saw only every other frame — the LRRTT that activates
  the responder's link never arrived and the handshake could not
  complete. Handshake now passes (15 checks, echo RTT 6806.7 ms).
- Handshake test sim substitution (ADR-018): the Mesh UDP Interface
  on `bat0` is set `enabled = no` when the device does not exist on
  the host (RNS hard-exits 255 otherwise); the rendered config is
  unchanged for real hardware. Node invocations use `-u`, failure
  logs print for all nodes, and evidence is kept on failure.
- `install-mbn.sh` step 9 idempotency (ADR-018): the rnsd ExecStart
  rewrite is applied to a temp copy and the final bytes compared, so
  a second run is a no-op instead of backing up and rewriting the
  unit on every run.
- Bridge stats writer race (ADR-018): per-thread tmp names, so the
  two pump threads can no longer collide on one tmp file and kill a
  pump (one direction of traffic silently stopping).
- `sim/mesh-simulator/mesh_sim.py` per-path liveness + TQ fix,
  `sim/ha-simulator/keepalived_sim.py` RLock deadlock fix,
  `tests/chaos/mesh-chaos.py` exit-4 startup handling, and
  `tests/chaos/ha-promotion.py` `auth_pass` directive check — all
  found by running the gate, all verified by the green gate run.
- Docs: ADR-014 (mesh + overlay), ADR-015 (overlay VPN choices +
  DTN hooks), ADR-016 (HA promotion measurement); architecture,
  deployment-guide, and troubleshooting sections for mesh + overlay;
  layer READMEs expanded from Phase 0 scaffolds to what was built.

## [0.3.0-phase2] — 2026-12-05
### Added
- Failover daemon (`ngpfi daemon`, unit `ngpfi-health-probe.service` —
  real now, still installed-not-enabled per ADR-010): thin loop around
  the pure Phase 0 state machine (ADR-004, ADR-013). Each cycle reloads
  persisted state (a CLI `uplink failover` is picked up live), runs
  the optimizer pass, probes every tier, feeds results into the
  machine, performs the returned actions (routing switch, DTN flag,
  structured event log to `ngpfi.log`), and persists state.
- Real probers (`cli/internal/prober`): Real (ping x2 anchors + curl
  HTTP 204 + dig; healthy at >= 2 of 4; fails fast at startup when a
  tool is missing) and Sim (fault-injector HTTP API). A probe error
  counts as a failed probe.
- Real routing drivers (`cli/internal/routing`): IP (`ip rule` fwmark
  -> table, idempotent; `ip route replace default` in the main table
  AND the active tier's table; gateway learned per interface,
  dev-only when none) and Model (routing-model.json, the sim/sandbox
  evidence path). P4 has no IP default route (DTN + deadmesh bridge
  own the path, Phase 4).
- DTN enable signal is real and testable: `<state-dir>/dtn-enabled`
  marker file, present exactly while on P4 (R5), plus `dtn_enabled`
  in probe-state.json. The Phase 4 DTN daemon watches the marker.
- NYC free mesh Wi-Fi optimizer (`cli/internal/optimizer`, ADR-012
  decided): discovery (`iw` scan + sim scanner), scoring 0–100
  (signal 30 / latency 25 / loss 15 / bandwidth 30), P1-class source
  alongside DePIN (wins P1 above the DePIN reference score 70, or
  whenever DePIN is down), captive-portal detection (HTTP 204 check)
  with auth surfaced to the operator — portal-present networks NEVER
  carry traffic. `ngpfi optimizer status` (+ `--json`) and
  `ngpfi optimizer portal-clear <network-id>` (sim: clears the
  modelled portal; real: records an operator attestation in
  portal-attestations.json and the daemon re-verifies with the 204
  check). optimizer-state.json is the Phase 5 dashboards/alerts hook.
- `ngpfi uplink status` is live: per-tier health + latency from the
  daemon's probe-state.json, active path, P1 source, transition
  counter, override, optimizer summary. `ngpfi logs -f` follows the
  daemon log stream.
- `ngpfi validate` warnings (exit 0, printed): portal auto-auth
  without a credentials secret file; optimizer enabled with no wlan
  interface. Resale without authorization still FAILS.
- Sim harness: fault-injector `/wifi` endpoints (3 emulated NYC
  networks — nycmesh-1234, LinkNYC with a portal that starts
  present, nycmesh-9876; up/down/degrade/portal/attach), radio
  emulator `nycmesh-wifi` + `linknyc` profiles,
  `sim/topology/nyc-wifi.yml` (real daemon against the injector).
- Chaos suite (`tests/chaos/`, `make chaos`): `uplink-cascade.py`
  (P1→P2→P3→P4→P3→P2→P1 with R2/R4 timings asserted, DTN on P4,
  zero flapping) and `nyc-wifi.py` (failover to/from Wi-Fi, portal
  gate, score-driven P1 source). 30-minute soak (`make soak`,
  `tests/chaos/soak.py`) with committed evidence in
  `tests/chaos/soak-*.md`.
- Config: `uplink.optimizer` block in the schema (enabled,
  wifi_interface, portal_auto_auth, credentials_secret — path only);
  gateway profile enables the optimizer; new example
  `config/examples/nyc-wifi-gateway.yaml`.
- Docs: ADR-012 finalized + ADR-013; architecture, deployment guide
  (daemon enable, NYC deployment notes), troubleshooting (NYC Wi-Fi
  + daemon entries), legal compliance (NYC Mesh / public Wi-Fi
  terms), operations runbook (daemon + optimizer procedures),
  sim + chaos READMEs, layer READMEs.
### Changed
- VERSION 0.2.0-phase1 → 0.3.0-phase2.
- `health-probe.service` unit now runs `ngpfi daemon` (was the
  `uplink status --daemon` placeholder); DTN/deadmesh units are still
  Phase 4 placeholders.
- Gateway installer step 8/9 wording: health-probe is a real daemon
  (still not enabled by the installer); Wi-Fi client step notes the
  portal-credentials secret file.
- Optimizer bug found and fixed in Phase 2: a candidate that is down
  could be selected. Down networks now score 0 and are ineligible.
- Attestations live in `portal-attestations.json` (CLI-written), not
  in optimizer-state.json, so a daemon rewrite can never wipe one.
### Fixed
- `ngpfi logs -f` and `uplink status --daemon` no longer exit 3 with
  a "lands in Phase 2" message; both are implemented.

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
