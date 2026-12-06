# L5 — ZeroTier

> **Status: Phase 3.** ZeroTier L2 Ethernet emulation overlay is
> built: config generator, installer, and tests.

## Selection

`security.wireguard_overlay: zerotier` in the node config picks this
overlay (schema enum; `tailscale` / `raw` / `none` are the others).

## What is rendered

`ngpfi render` emits `overlay/zerotier-join.sh` per gateway node:

- `zerotier-cli join @ZEROTIER_NETWORK_ID@`

The network id is a placeholder — 16 lowercase hex characters,
supplied by the operator at install time, never rendered and never
committed. `cli/internal/overlay.ValidateZeroTierNetworkID` enforces
the format (16 lowercase hex); the installer enforces it again.

## Installer

`install.sh --script <zerotier-join.sh> [--network-id <16-hex> |
--network-id-file <0600 file>]` checks the binary and the script,
validates the network id, and stops there. It never joins (ADR-010):
the operator runs `zerotier-cli join <16-hex>` by hand.

No paid dependency: ZeroTier free tier.

## Validation

`cli/internal/overlay` (package + tests) covers the network-id
format and the join script shape. `install-gateway.sh` step 10
validates the rendered join script after apply and prints the
operator steps.
