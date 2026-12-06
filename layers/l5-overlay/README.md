# L5 — Overlay / Security

> **Status: Phase 3.** Reticulum, WireGuard (Tailscale + raw WG),
> and ZeroTier integrations are built (config generators + installers
> + tests). DTN is hooks only in Phase 3 — the daemon lands in
> Phase 4.

## Layout

- `reticulum/` — Reticulum overlay transport. The real RNS config is
  rendered per MBN node (`reticulum.conf` — see
  `layers/l1-mesh/lora/README.md`), identities are generated once
  with `rnid -g` and stored 0600, and a real Reticulum handshake
  runs across the LoRa emulator (`tests/e2e/mesh-reticulum-handshake.py`).
  Reticulum is integrated, never reimplemented (ADR-014).
- `wireguard/` — raw WireGuard + Tailscale. Rendered per gateway
  node from `security.wireguard_overlay`: `raw` → `overlay/wg0.conf`
  (overlay /32s carved from the top of the mesh /16 — `gn-01` →
  `10.20.0.201`); `tailscale` → `overlay/tailscale-up.sh`
  (authkey by 0600 secret file, `--advertise-routes=<mesh subnet>`,
  `--accept-dns=false`). `install.sh` / `install-tailscale.sh` install
  and validate, never activate (ADR-010).
- `zerotier/` — ZeroTier L2 emulation. Rendered per gateway node:
  `overlay/zerotier-join.sh` (`zerotier-cli join
  @ZEROTIER_NETWORK_ID@` — the network id is a 16-hex placeholder,
  never a real id). `install.sh` validates the id format and the
  binary, never joins (ADR-010).
- `dtn/` — DTN hooks only (Phase 3). The hook table, queue file
  format, and `dtn-hook.sh` are documented in `hooks.md`; the daemon
  (bundle store, store-and-forward, expiry) is Phase 4 and is not
  documented as done anywhere.

## Key rule (ADR-015)

No key material is ever rendered: WireGuard private keys are
`@WG_PRIVATE_KEY@` placeholders substituted at install time from a
0600 secret file; Tailscale authkeys live in a 0600 secret file;
ZeroTier network ids are placeholders. `ngpfi` never sees, logs, or
stores a secret. No paid dependency: Tailscale free tier or
self-hosted headscale; ZeroTier free tier; raw WireGuard needs
nothing.

## Overlay addressing

Overlay /32s come from the top of the mesh /16 (`10.20.0.200/24`);
node mesh IPs live at `.1`–`.10`, so there is no collision. Gateway
overlay IP = mesh base + 200 + node index.
