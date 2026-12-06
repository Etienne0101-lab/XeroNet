# Security Model — NGP-FI

> **Status: Phase 0 scope stub.** The threat model below is the spec's
> §16.1, restated. Enforcement mechanisms land with their phases; the
> Phase 0 items (default-deny rendered firewall, identity permission
> checks, no secrets in artifacts) are implemented and tested.

## Threat model (§16.1)

| Threat | Mitigation | Status |
|---|---|---|
| Passive interception | Reticulum E2E, forward secrecy | **Phase 3: built** (Reticulum overlay, real handshake tested); Phase 5 (controller) |
| Rogue mesh node | Cryptographic identity (Ed25519) | **Phase 3: built** (`rnid -g` identity, 0600, never logged; `ngpfi mesh peers`) |
| Public Wi-Fi upstream snooping | Reticulum + WireGuard tunnel | **Phase 3: built** (WireGuard/Tailscale/ZeroTier overlay); Phase 5 |
| Port scan from Internet | Default-deny firewall; no inbound | **Phase 0: rendered + tested** |
| Physical theft | Full-disk encryption; remote wipe | Operator procedure (Phase 1) |
| DoS on gateway | Rate limits; connection tracking limits | Phase 1 |

## Trust boundaries

```
UNTRUSTED ──► Uplink ──► GATEWAY ──► Mesh (semi-trusted) ──► Service plane
                           │
                    firewall + NAT + IDS
```

## Key handling

- Reticulum identity is generated on first boot, stored with `0600`,
  never logged. `ngpfi doctor` fails on a world-readable identity file.
- No secrets in rendered artifacts — artifacts reference secret/env files
  by path only. Tested: `TestNoSecretsInArtifacts`.
- No hardcoded credentials, keys, or IPs in source or images (CI secret
  scan; `gitleaks`).

## Default posture (tested)

- Default-deny inbound on all interfaces (`TestGatewayFirewallDefaultDeny`).
- `ngpfi doctor` warns on: world-readable identity, open inbound ports
  (telnet), default credentials, disabled encryption (where checkable).
- `ngpfi validate` fails on `resale: true` without
  `legal.authorization_ref`.
- The Phase 5 API/UI is loopback by default and unauthenticated;
  token auth is Phase 6. Non-loopback binds are MGMT-VLAN-only
  behind the nftables rule (9100/tcp + 22/tcp from the MGMT subnet
  only).

## Audit checklist (Phase 6)

- Threat-model test suite green.
- Firewall-posture tests green.
- Secret-leakage scan clean.
- Dependency audit clean.
