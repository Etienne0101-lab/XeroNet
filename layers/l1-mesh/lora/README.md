# L1 — LoRa

> **Status: Phase 3.** Meshtastic + Reticulum transport config are
> built; the real Reticulum handshake runs across the LoRa emulator.

## What is rendered (per MBN node)

`ngpfi render` emits, under `etc/ngpfi/<node>/`:

- `meshtastic-channel.yaml` — real Meshtastic export shape
  (`channel_settings` + `lora_config`): channel 0, name `ngpfi-mesh`,
  modem preset `LONG_FAST`, region `US`, hop limit 3, tx power 20 dBm.
  The PSK is **never rendered**: the file carries
  `psk: <see /var/lib/ngpfi/secrets/meshtastic.psk>` and the
  installer substitutes the base64 PSK from that 0600 secrets file at
  install time. The adapter test (`tests/e2e/mesh-adapter.py`) builds
  real `ChannelSettings` + `LoRaConfig` protobufs from the rendered
  values and serializes them — the config is the real Meshtastic
  config, not a lookalike.
- `reticulum.conf` — a REAL Reticulum config file (configobj INI,
  exactly what `rnsd` reads from `/etc/reticulum/config`):
  `[reticulum]` with `enable_transport = yes`, `share_instance = yes`,
  `instance_name = <node>`; `[interfaces]` with a `[[LoRa Pipe
  Interface]]` (PipeInterface, command
  `/usr/local/bin/ngpfi-lora-bridge --device /dev/ttyUSB0 --baud 115200`)
  and a `[[Mesh UDP Interface]]` (UDPInterface, `device = bat0`,
  `port = 4242` — Reticulum over the BATMAN-adv mesh). The adapter
  test parses it with RNS's own vendored configobj and resolves every
  interface `type` to a real `RNS.Interfaces` class.

## Identity

The node identity file is `security.reticulum.identity_path`
(default `/var/lib/ngpfi/reticulum` — a file, not a directory).
`install-mbn.sh` generates it once with the real `rnid -g`, stores it
0600, and never logs it (not even its hash). If no Reticulum tooling
is present, generation is deferred to first boot and the installer
says so plainly instead of fabricating a file. This is the node's
long-lived mesh identity, distinct from rnsd's auto-managed transport
identity under the config dir. `ngpfi-reticulum.service` (the rnsd
unit) is installed but NOT enabled (ADR-010).

## Bridges

- `lora-serial-bridge.py` — **real hardware**: shuttles bytes
  between RNS PipeInterface (stdin/stdout, HDLC frames) and a serial
  LoRa HAT (`/dev/ttyUSB0`, pyserial). Adds no delay, loss, or
  framing of its own. Untested on hardware — says so in its header.
- `sim/mesh-simulator/lora_bridge.py` — **test stand-in**: the same
  PipeInterface side plus a hub that applies the §9 LoRa model
  (1 s floor latency, 5% loss, 1 kbps, HDLC framing). Swapping the
  two is the one-line `command` change in `reticulum.conf` — proven
  by the adapter test, which asserts the serial device is the ONLY
  hardware-dependent line in the file.

## LoRa profile floor (documented)

The sim and the handshake test use the documented LoRa profile
floor — 1 s latency, 5% loss, ~1 kbps — not the ceiling (up to 30 s).
At the ceiling, OGM purge windows and a 3-packet handshake would
take minutes; the floor keeps the mesh testable while staying inside
the documented ranges. LoRa hops carry a higher hop penalty (100 vs
HaLow 30), so a LoRa path always scores below the same-length HaLow
path, and a HaLow drop fails over to LoRa without the peer
disappearing (`tests/chaos/mesh-chaos.py`, Gate G3 d).
