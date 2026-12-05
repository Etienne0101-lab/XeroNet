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
| `radio-emulator/` | Userspace UDP proxy skeleton with configurable bandwidth / latency / loss profiles for HaLow, LoRa, and cellular links. `--self-test` validates the profiles without binding a socket. | Full proxy: BATMAN-adv over a veth bridge (HaLow), ~1 kbps / 1–30 s / 5–20 % loss (LoRa), NAT'd gateway with injectable outages (cellular). |
| `uplink-fault-injector/` | HTTP API server (stdlib only) holding per-tier state in a JSON file: bring any tier up/down, degrade latency, drop packets, blackhole DNS. `--self-test` exercises the state transitions. | Chaos-test driver: the API the `tests/chaos` suite calls to inject P1–P4 failures and assert failover timings (R3/R4). |
| `topology/` | docker-compose topologies: `single-node`, `three-node-mesh`, `full-five-node`, `gateway-ha`. Phase 0: compose files validate as YAML and reference the `ngpfi-sim` image (Dockerfile builds the CLI into a minimal image). | E2E topologies for Phases 1–5: containers run the real `ngpfi` binary against emulated radios. |

## Fault-injector API (Phase 0, implemented)

State file: JSON, default `./fault-state.json` (override with
`--state-file`). All endpoints return JSON.

```
GET  /status                 # all tiers + faults
POST /tiers/{name}/down      # name in depin|tvws|cellular|lora
POST /tiers/{name}/up
POST /tiers/{name}/degrade   # {"latency_ms": N, "loss_pct": N}
POST /tiers/{name}/blackhole-dns
POST /reset                  # all tiers up, faults cleared
```

Run: `python3 sim/uplink-fault-injector/fault-injector.py --port 8901`
Self-test: `python3 sim/uplink-fault-injector/fault-injector.py --self-test`

## Radio emulator profiles (Phase 0, defined; proxying lands Phase 1)

| Profile | Bandwidth | Latency | Loss | Models |
|---|---|---|---|---|
| `halow` | 2–10 Mbps | 5–20 ms | 0–2 % | 802.11ah + BATMAN-adv hop |
| `lora` | ~1 kbps | 1–30 s | 5–20 % | SX1262 / Meshtastic flooding |
| `cellular` | 5–50 Mbps | 30–80 ms | 0–1 % | NAT'd uplink with outages |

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
make sim            # self-tests: fault-injector + emulator + topology YAML
docker compose -f sim/topology/single-node.yml config -q   # validate topology
```
