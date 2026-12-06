# L5 — Reticulum

> **Status: Phase 3.** Encrypted transport overlay + identity
> management are built and tested with the real Reticulum
> implementation (RNS 1.6.2). Integrated, never reimplemented.

## What NGP-FI does with Reticulum

Reticulum is the L5 overlay transport: it carries mesh traffic over
both the HaLow/BATMAN-adv mesh (UDP over `bat0:4242`) and the LoRa
fallback (PipeInterface to the LoRa bridge). NGP-FI does not
reimplement any of it — it renders RNS's real config file, generates
real identities with RNS's own `rnid` tool, and runs `rnsd` as the
transport daemon.

## Config

Per MBN node, `ngpfi render` emits `reticulum.conf` (installed to
`/etc/reticulum/config` by `install-mbn.sh`):

- `[reticulum]`: `enable_transport = yes`, `share_instance = yes`,
  `instance_name = <node>`.
- `[interfaces]`:
  - `[[LoRa Pipe Interface]]` — `type = PipeInterface`,
    `command = /usr/local/bin/ngpfi-lora-bridge --device /dev/ttyUSB0
    --baud 115200` (real hardware) or the sim bridge endpoint
    (test). This one line is the ONLY hardware-dependent line in the
    file — the adapter test asserts that.
  - `[[Mesh UDP Interface]]` — `type = UDPInterface`, `device = bat0`,
    `port = 4242`.

The adapter test (`tests/e2e/mesh-adapter.py`) parses the rendered
file with RNS's own vendored configobj and resolves every interface
`type` to a real `RNS.Interfaces` class.

## Identity

- Node identity: `security.reticulum.identity_path` (default
  `/var/lib/ngpfi/reticulum`, a file). Generated once with
  `rnid -g`, stored 0600, never logged — not even its hash. Deferred
  to first boot when no Reticulum tooling is present (the installer
  says so; it never fabricates a file). Asserted 0600 by the
  handshake test and the installer idempotency test.
- Transport identity: rnsd manages its own at
  `<configdir>/storage/transport_identity`. Distinct from the node
  identity; NGP-FI never touches it.

## Handshake (Gate G3 b)

`tests/e2e/mesh-reticulum-handshake.py` runs two REAL RNS instances
(provisions a persistent venv at `~/.local/share/ngpfi/rns-venv` if
none is found) connected through the LoRa emulator bridge, announces
a `ngpfi.mesh.linktest` destination, establishes a real `RNS.Link`,
and echoes `ngpfi-handshake:<node>:<ts>` both ways with a measured
RTT. If the venv cannot be provisioned it SKIPs with exit 2 and a
plain reason — the handshake is never faked. `ngpfi mesh peers
--json` is then checked against the initiator state dir: the
Reticulum peer (mbn-02, transport `lora`, source `reticulum`) must
appear.

## Unit

`ngpfi-reticulum.service` runs `rnsd --config /etc/reticulum`.
Installed by `install-mbn.sh`, NOT enabled (ADR-010); the installer
rewrites the `rnsd` path when it lives elsewhere (pip `--user`).
