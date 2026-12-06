# Troubleshooting — NGP-FI

> **Status: Phase 3.** Entries cover what exists today (build,
> validate, render, doctor, sim, daemon, optimizer, mesh + overlay,
> HA promotion). The table grows as Phases 4–6 land; entries for
> unbuilt features are marked with their phase rather than written
> as if they worked.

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
| 21 | `ngpfi daemon` exits 3: `real prober unavailable: ping/curl/dig` | A probe tool is missing from PATH on the gateway | Install `iputils-ping`, `curl`, `bind-dnsutils` (OpenWrt: `opkg install iputils-ping curl bind-dig`); or run the daemon with `--prober sim` against the fault injector for testing |
| 22 | `ngpfi daemon` exits 3: `unknown prober` / `unknown routing driver` | Typo in `--prober` / `--routing` | Use `sim` or `real` for the prober, `sim` or `ip` for routing |
| 23 | Daemon runs but `uplink status` shows no latency (`-1`) and tiers never go Up | Probes fail: ICMP blocked (raw sockets need privilege) or the anchors are unreachable from this network | Check `ping -c1 1.1.1.1` by hand; on a host without raw-socket rights the real prober cannot run — use the sim backend for testing, or run the daemon as root on the gateway |
| 24 | Routing switch logged as `routing-switch-failed` | `ip` commands need CAP_NET_ADMIN; the daemon is not root | Run the daemon as root (systemd unit does), or use `--routing sim` for testing — the model driver records the switch instead |
| 25 | Portal never clears: `optimizer status` still shows `portal_action_required` after `portal-clear` | The portal is genuinely still present (auth not completed), or the daemon has not re-verified yet (one probe interval) | Complete the authentication in a browser first, then re-run `portal-clear`; wait one probe interval and re-check `optimizer status`. If the 204 check still sees a portal, the network stays ineligible by design — never force it |
| 26 | Network scores well but is never selected | It is ineligible: portal present, signal < -85 dBm, bandwidth < 256 kbps, or the network is down | Read the `reason` field in `optimizer status --json`; fix the cause (clear the portal, improve the antenna, wait out the outage) — the optimizer never overrides eligibility |
| 27 | Attach succeeds but no traffic flows through the Wi-Fi network | The network was selected but P1's source is still DePIN (score below the DePIN reference 70), or the routing model still points at the WAN | Check `uplink status`: `p1_source` tells which source carries P1. A selected network below 70 only carries P1 when DePIN is down — that is the design (ADR-012), not a bug. If `p1_source` is `nycwifi` and still no traffic, check the routing model iface and `ip route` on the gateway |
| 28 | `ngpfi validate` warns `portal_auto_auth ... no credentials_secret` | Auto-auth is configured without the secret file, so it stays disabled | Add `uplink.optimizer.credentials_secret: /var/lib/ngpfi/secrets/wifi-portal.conf` (path only, 0600 file with the credentials), or set `portal_auto_auth: false`. The warning never fails validation |
| 29 | `ngpfi validate` warns `optimizer enabled but no node declares interfaces.wlan` | The optimizer is enabled but no gateway/edge node has a Wi-Fi client interface | Add `wlan: wlan0` to the gateway's `interfaces`, or disable the optimizer |
| 30 | Daemon log shows `P1 source switched` every cycle (flapping between DePIN and Wi-Fi) | Scores are hovering at the 70 threshold (marginal network) | The source switch is not a failover transition (no R2/R4 crossing), but a marginal network should not win P1: degrade the score (the network's latency/loss will push it under 70) or take the network down in the injector / remove it from the secret file until it is stable |
| 31 | `uplink failover p2` does not change `uplink status` | The daemon picks up an override within one probe interval; the status you read may predate it | Wait one interval (30 s default) and re-run `uplink status`; check `ngpfi logs` for the `override-set` event. If the daemon is not running, the override is recorded but nothing applies it — start the daemon |
| 32 | `ngpfi mesh peers` exits 4 (degraded) | No mesh state exists yet (the sim/collector has not written `mesh-peers.json`, and no live `batctl o` output is available) | Start the mesh sim (`python3 sim/mesh-simulator/mesh_sim.py`) or the collector; `mesh peers` is degraded, not broken, with no state — see `cli/internal/mesh` |
| 33 | `ngpfi mesh peers` shows a peer that was removed | The peer table is pruned on OGM purge semantics (5 s in the sim, 2 min CLI read window) — a peer survives until its last OGM ages out | Wait out the purge window and re-run; `tests/chaos/mesh-chaos.py` asserts convergence after a mid-test kill (≤ 15 s) |
| 34 | Mesh peer shows `transport=lora` and TQ < 255 after a HaLow drop | That is the design, not a failure: the HaLow link dropped and the LoRa path took over (hop penalty 100 vs HaLow 30, so TQ is lower) | Restore the HaLow link; the peer returns to `transport=halow`, TQ 255. If it stays on LoRa, the HaLow link is still down — check `halow.conf` / `mesh-up.sh` |
| 35 | `install-mbn.sh` says "no HaLow interface detected" / "no /dev/ttyUSB0" | The HaLow / LoRa HAT is absent on this host | Warning only — the config is installed and the §9 emulator is the test stand-in. Real hardware swaps in by config (ADR-014) |
| 36 | `install-mbn.sh` says identity generation "deferred to first boot" | No Reticulum tooling (`rnid`/`rnsd`) on this host | Install Reticulum (`pip install rns` in a venv, or the distro package), then run `rnid -g /var/lib/ngpfi/reticulum` once (0600, never log it). The installer never fabricates an identity file |
| 37 | Reticulum handshake test SKIPs (exit 2) | The RNS venv could not be provisioned (no network for `pip install rns`, or no Python venv support) | Provision it by hand: `python3 -m venv ~/.local/share/ngpfi/rns-venv && ~/.local/share/ngpfi/rns-venv/bin/pip install rns`, then re-run `make e2e`. A skip is reported plainly — never faked as a pass |
| 38 | Adapter test fails: `reticulum.conf` does not parse under RNS's own parser | A hand-edited config broke the RNS configobj format | Re-render (`ngpfi render config/examples/three-node-mesh.yaml --out <dir>`) and diff; the rendered file is the source of truth |
| 39 | `mesh-adapter` fails: "exactly one hardware-dependent line" | A second `/dev/...` line entered `reticulum.conf` | Only the PipeInterface `command` may reference hardware — remove the other line from the render template, not from the config |
| 40 | `ha-promotion.py` prints `[MEASURED] promotion ... vs 10 s target` above target | Promotion took longer than the G5 10 s target | Phase 3 measures and reports honestly; the 10 s target is a G5 gate, re-verified in Phase 5 (ADR-016). The test passes on a bounded promotion (< 30 s). If promotion is unbounded, check `advert_int` / priorities in `sim/topology/gateway-ha.yml` |
| 41 | `install-gateway.sh` says "no overlay configured" | `security.wireguard_overlay` is `none`/empty on that node | Expected when no overlay is selected. To add one, set `wireguard_overlay: tailscale|zerotier|raw` in the node config and re-run the installer (step 10 validates the artifact and prints the operator steps) |

## General approach

1. Reproduce with the smallest command (`ngpfi validate`, `ngpfi doctor`).
2. Re-run with `--json` for machine-readable output.
3. Check `DECISIONS.md` — the behaviour may be an accepted trade-off.
4. If a gate fails, quote the exact command + output; "it should work" is
   not a diagnosis.
