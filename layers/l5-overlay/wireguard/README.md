# L5 — WireGuard

> **Status: Phase 3.** Tailscale + raw WireGuard inter-segment mesh
> VPN are built: config generators, installers, and tests.

## Selection

`security.wireguard_overlay` in the node config picks the overlay:
`tailscale`, `zerotier`, `raw`, or `none` (schema enum). This layer
covers `tailscale` and `raw`; ZeroTier lives in `../zerotier/`.

## Raw WireGuard

`ngpfi render` emits `overlay/wg0.conf` per gateway node (ADR-015):

- `[Interface]`: `Address = <overlay /32>` (carved from the top of
  the mesh /16 — `gn-01` → `10.20.0.201`), `PrivateKey =
  @WG_PRIVATE_KEY@` (placeholder — never a real key),
  `ListenPort = 51820`.
- `[Peer]` sections are rendered when peers are configured; with no
  peers the file carries a comment saying so.

`install.sh --artifact <wg0.conf> --key-file <0600 private key>`
substitutes the placeholder from the key file (`wg genkey`, one line,
0600), installs to `/etc/wireguard/wg0.conf` (0600), and validates
with `wg` when present. It refuses an artifact without the
placeholder (a rendered real key must never be installed). It never
activates: `wg-quick up wg0` is a manual operator step (ADR-010).

## Tailscale

`ngpfi render` emits `overlay/tailscale-up.sh` per gateway node:

- `tailscale up --authkey-file /var/lib/ngpfi/secrets/tailscale.authkey
  --advertise-routes=<mesh subnet> --accept-dns=false`

The authkey is never rendered — it lives in the 0600 secret file the
script references. `install-tailscale.sh --script <up script>
--authkey-file <0600 file>` checks the binary, the script, and the
secret file (and refuses a script containing an `tskey-` value). It
never runs `tailscale up` (ADR-010).

No paid dependency: Tailscale free tier, or a self-hosted headscale
control plane — pass `--login-server` to the up script for headscale
(the rendered script notes this).

## Validation

`cli/internal/overlay` (package + tests) validates the generated
configs structurally: placeholder present, Address a CIDR, peer
public keys 44-char base64, AllowedIPs CIDRs. `install-gateway.sh`
step 10 validates the rendered overlay artifacts after apply and
prints the operator steps.
