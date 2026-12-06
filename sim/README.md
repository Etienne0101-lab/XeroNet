# NGP-FI Simulation Harness (§9)

CI has no radios. This harness emulates the hardware behind the **same
interfaces** real hardware uses, so swapping an emulator for real hardware
is a config change only — no code change. That claim is proven by an
adapter test (Phase 1+): the failover daemon talks to the same probe
targets and the same routing tables whether the uplink is a cellular modem
or `sim/uplink-fault-injector`.

## Components

| Component | What it is (Phase 0) | What it becomes |
|---|---|---|
| `radio-emulator/` | Userspace UDP proxy with configurable bandwidth / latency / loss profiles for HaLow, LoRa, and cellular links. Phase 1: the proxy loop is implemented (`run_proxy` / `_proxy_loop`); `--self-test` drives it over AF_UNIX socketpairs where UDP loopback is blocked, and `make e2e` drives the cellular profile end-to-end. Phase 2: `nycmesh-wifi` and `linknyc` profiles added (the emulated NYC Wi-Fi uplink, ADR-012). | Full proxy: BATMAN-adv over a veth bridge (HaLow), ~1 kbps / 1–30 s / 5–20 % loss (LoRa), NAT'd gateway with injectable outages (cellular). |
| `uplink-fault-injector/` | HTTP API server (stdlib only) holding per-tier state in a JSON file: bring any tier up/down, degrade latency, drop packets, blackhole DNS. `--self-test` exercises the state transitions. Phase 2: `/wifi` endpoints (3 emulated NYC networks — nycmesh-1234, LinkNYC with a portal that starts present, nycmesh-9876; up/down/degrade/portal/attach) — the chaos-test driver for failover to/from NYC Wi-Fi and the portal gate. | Chaos-test driver: the API the `tests/chaos` suite calls to inject P1–P4 failures and assert failover timings (R3/R4). |
| `mesh-simulator/` | **Phase 3:** OGM engine modelling the BATMAN-adv mesh (1 s interval, 5 s purge, TQ decay with hop penalty 30 HaLow / 100 LoRa, dedup by originator+seqno, liveness vs routing kept separate). HTTP API: `/status`, `/peers?node=`, `/nodes/{id}/kill|start`, `/links/{a}/{b}/down|up` (per-transport), `/reset`. Writes `mesh-peers.json` + per-node `mesh-peers-<node>.json` (atomic) — the files `ngpfi mesh peers` reads. `--self-test` asserts formation, kill/prune, rejoin, and HaLow radio-loss → LoRa takeover. | Three-node (and larger) BATMAN-adv mesh formation, node-removal convergence, and radio-loss failover — Gate G3 (a/c/d) evidence. |
| `mesh-simulator/lora_bridge.py` | **Phase 3:** the LoRa test stand-in — a hub + PipeInterface endpoints shuttling RNS HDLC frames between two Reticulum instances, applying the §9 LoRa model at the documented floor (1 s latency, 5% loss, 1 kbps). Stdlib only. | The link the real Reticulum handshake runs across (Gate G3 b). The real-hardware counterpart is `layers/l1-mesh/lora/lora-serial-bridge.py`; swapping them is one config line. |
| `ha-simulator/` | **Phase 3:** VRRP/keepalived model per RFC 3768 (MASTER advertises every `advert_int`; BACKUP promotes after 3×`advert_int` + skew, skew = (256−priority)/256 s; preempt on). HTTP API: `/status`, `/nodes/{id}/kill|start`, `/reset`. `--self-test` asserts initial MASTER, promotion timing ≈ master-down interval, and preempt on return. | Gateway-HA standby promotion measurement (ADR-016). The 10 s target is a G5 gate — Phase 3 measures honestly, Phase 5 re-verifies. |
| `topology/` | docker-compose topologies: `single-node`, `three-node-mesh`, `full-five-node`, `gateway-ha`, `gateway-wifi-client` (Phase 1 stub: a stub NYC Mesh AP container), `nyc-wifi` (Phase 2: the real `ngpfi daemon` — sim prober/routing — against the fault injector; the chaos suite's topology). Phase 0: compose files validate as YAML and reference the `ngpfi-sim` image (Dockerfile builds the CLI into a minimal image). Phase 3: `three-node-mesh.yml` gains mbn-03 + an `x-ngpfi-mesh` section (ogm interval, purge, seed, observer, uplink flags, links with transports); `gateway-ha.yml` gains `x-ngpfi-ha` (virtual IP 10.20.0.1, VRID 51, advert_int 1 s, gn-01 priority 100 MASTER / gn-02 priority 90 BACKUP). | E2E topologies for Phases 1–5: containers run the real `ngpfi` binary against emulated radios. |

## E2E tests (Phase 1, Gate G1 a/b; Phase 3, Gate G3 b)

`tests/e2e/split-dns-and-uplink.py` (wrapper: `tests/e2e/split-dns-and-uplink.sh`,
`make e2e`): renders the full five-node config with a dead upstream,
runs the real `dnsmasq` on the rendered `split-dns.conf`, and asserts
`*.mesh.local` resolves to the service plane while external names get
no answer — then blackholes all four uplink tiers via the fault
injector and asserts local names STILL resolve; then fails over to P3
via the real `ngpfi uplink` state machine and pushes a datagram through
the cellular radio-emulator proxy loop.

`tests/e2e/mesh-reticulum-handshake.py` (Phase 3, Gate G3 b): two REAL
Reticulum instances (RNS 1.6.2, provisioned in a persistent venv at
`~/.local/share/ngpfi/rns-venv` if none is found) connected through the
LoRa emulator bridge, announcing a `ngpfi.mesh.linktest` destination,
establishing a real `RNS.Link`, and echoing
`ngpfi-handshake:<node>:<ts>` both ways with a measured RTT. Identities
are generated with the real `rnid -g` and asserted 0600. If the venv
cannot be provisioned it SKIPs with exit 2 and a plain reason — the
handshake is never faked. `tests/e2e/mesh-adapter.py` proves the
config-only hardware swap: the rendered `reticulum.conf` parses under
RNS's own vendored configobj with every interface type resolving to a
real `RNS.Interfaces` class, the rendered Meshtastic channel builds
real protobufs, every `batman-adv.conf` line matches batctl's command
grammar, and the serial device is the ONLY hardware-dependent line in
the file.

Sandbox caveat (honest): this VM blocks UDP `sendto` (EPERM), so the
test queries DNS over TCP (`dig +tcp` — same dnsmasq, same config) and
drives the proxy loop over AF_UNIX socketpairs injected into the same
`_proxy_loop` that `run_proxy` uses over UDP. On a host with UDP
loopback, the same checks pass over UDP.

## Fault-injector API (Phase 0, implemented; Wi-Fi endpoints Phase 2)

State file: JSON, default `./fault-state.json` (override with
`--state-file`). All endpoints return JSON.

```
GET  /status                 # all tiers + faults
POST /tiers/{name}/down      # name in depin|tvws|cellular|lora
POST /tiers/{name}/up
POST /tiers/{name}/degrade   # {"latency_ms": N, "loss_pct": N}
POST /tiers/{name}/blackhole-dns
POST /reset                  # all tiers up, faults cleared (Wi-Fi too)
```

Wi-Fi (Phase 2, ADR-012) — 3 emulated NYC networks:

```
GET  /wifi                   # all networks + attached id
POST /wifi/{id}/down         # id in nycmesh-1234|linknyc|nycmesh-9876
POST /wifi/{id}/up
POST /wifi/{id}/degrade      # {"latency_ms": N, "loss_pct": N, "bandwidth_kbps": N}
POST /wifi/{id}/portal       # {"portal": true|false} — portal present/absent
POST /wifi/{id}/attach       # attach (exclusive — detaches any other)
POST /wifi/{id}/detach
```

Default Wi-Fi state: `nycmesh-1234` (NYC Mesh, -55 dBm, 25 ms, 1 % loss,
25 Mbps, no portal, score ~78); `linknyc` (LinkNYC, -50 dBm, 20 ms, 0 %,
50 Mbps, **portal present**, score ~90 when cleared); `nycmesh-9876`
(NYC Mesh, -72 dBm, 60 ms, 3 %, 8 Mbps, no portal, score ~55–58).

Run: `python3 sim/uplink-fault-injector/fault-injector.py --port 8901`
Self-test: `python3 sim/uplink-fault-injector/fault-injector.py --self-test`

## Radio emulator profiles (Phase 0, defined; proxying Phase 1; Wi-Fi Phase 2)

| Profile | Bandwidth | Latency | Loss | Models |
|---|---|---|---|---|
| `halow` | 2–10 Mbps | 5–20 ms | 0–2 % | 802.11ah + BATMAN-adv hop |
| `lora` | ~1 kbps | 1–30 s | 5–20 % | SX1262 / Meshtastic flooding |
| `cellular` | 5–50 Mbps | 30–80 ms | 0–1 % | NAT'd uplink with outages |
| `nycmesh-wifi` | 10–50 Mbps | 10–40 ms | 0–3 % | NYC Mesh node as Wi-Fi uplink |
| `linknyc` | 5–20 Mbps | 20–60 ms | 0–2 % | LinkNYC kiosk as Wi-Fi uplink |

## Fidelity limits (honest)

- Emulators model **link behaviour** (bandwidth/latency/loss), not RF
  physics: no interference, multipath, or regulatory duty-cycle limits.
- BATMAN-adv runs over veth in the emulator; real HaLow MAC timing is not
  reproduced. Throughput numbers from the harness are relative, not
  absolute — the 500 Mbps gateway requirement (§7.1) is proven on real
  hardware, not in the harness.
- LoRa timing is emulated at the packet level; airtime regulations
  (e.g. EU 1 % duty cycle) are a deployment concern, not a harness one.

## Running

```sh
make sim            # self-tests: fault-injector + emulator + mesh sim + HA sim + topology YAML (+ e2e when dnsmasq/dig exist)
make e2e            # split-DNS + P3 e2e test (hard-requires dnsmasq + dig + built binary) + Reticulum handshake + adapter test
make chaos          # failover cascade + NYC Wi-Fi chaos tests + mesh chaos + HA promotion (~2 min)
make soak           # 30-minute no-flap soak (~31 min; do not shorten)
docker compose -f sim/topology/single-node.yml config -q   # validate topology
```
