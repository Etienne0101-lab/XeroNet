# L1 — Mesh / Radio

> **Status: Phase 3.** HaLow + BATMAN-adv (primary mesh) and LoRa +
> Meshtastic + Reticulum (fallback transport) are built and tested:
> real configs rendered by `ngpfi render`, real provisioning by
> `installers/install-mbn.sh`, real mesh formation in the sim harness
> (`sim/mesh-simulator/`), a real Reticulum handshake across the LoRa
> emulator (`tests/e2e/mesh-reticulum-handshake.py`), and chaos tests
> for node-kill and HaLow radio-loss (`tests/chaos/mesh-chaos.py`).
> The Wi-Fi AP role is Phase 1 (edge) and unchanged here.

## Layout

- `halow/` — HaLow radio (Morse Micro 802.11ah HAT) + BATMAN-adv
  bring-up. Rendered artifacts: `halow.conf` (`iw` mesh-point join,
  mesh IP per node), `batman-adv.conf` (the real `batctl` command set),
  `gate-advertisement.conf` (any MBN with an uplink advertises
  Internet reachability — `batctl gw_mode server`; without an uplink
  it runs `gw_mode off`), `mesh-up.sh` (operator bring-up script).
- `lora/` — LoRa fallback: Meshtastic channel config
  (`meshtastic-channel.yaml`, real export shape, LONG_FAST / US) and
  the Reticulum transport config (`reticulum.conf`, real RNS config
  file). The PSK is never rendered — it lives in
  `/var/lib/ngpfi/secrets/meshtastic.psk` (base64, 0600) and the
  installer substitutes it at install time.
- `lora/lora-serial-bridge.py` — the real-hardware bridge between
  Reticulum's PipeInterface and a serial LoRa HAT (`/dev/ttyUSB0`).
  The sim counterpart is `sim/mesh-simulator/lora_bridge.py`, which
  applies the §9 LoRa model (1 s floor latency, 5% loss, 1 kbps).
  Swapping one for the other is a single config line — proven by
  `tests/e2e/mesh-adapter.py`.

## How the mesh is modelled (ADR-005, ADR-014)

BATMAN-adv is never reimplemented: NGP-FI integrates it through its
real `batctl` command set and interface config, and the sim models
the OGM exchange faithfully (originator table, TQ with hop penalty,
purge timeout). The sim's OGM rules: 1 s interval, 5 s purge,
per-link seeded RNG, liveness (any fresh OGM refreshes `last_seen`)
separate from routing (routing fields change only on a better OGM or
a >2×-interval delivery gap, so a HaLow drop fails over to LoRa
without the peer disappearing).

## Peer visibility

`ngpfi mesh peers` (and `--json`) merges the BATMAN-adv originator
table (`mesh-peers.json`, written by the sim/collector) with the
Reticulum peer table (`reticulum-peers.json`, written by RNS
announces). After a node removal the table converges: the removed
node disappears and the remaining mesh stays connected — asserted by
`tests/chaos/mesh-chaos.py`.

## Limits (honest)

- No real radios were present during development: HaLow/BATMAN-adv
  behaviour is proven in the sim and by structural validation of the
  real command set (`batctl` is not installed in the sandbox — the
  grammar check says so). The adapter test proves the configs are
  the real implementations' configs.
- The LoRa sim uses the documented profile floor (1 s latency, 5%
  loss, 1 kbps) rather than the ceiling (up to 30 s), or OGM purge
  windows and a 3-packet handshake would take minutes. Disclosed in
  code and docs.
