# Security Model — NGP-FI

> **Status: Phase 6 verified.** This document describes the system
> as built. Every mechanism below names the phase that built it and
> the test that proves it; anything not built is labelled as such
> instead of being claimed.

## Threat model (§16.1)

| Threat | Mitigation | Status |
|---|---|---|
| Passive interception | Reticulum E2E (X25519/Ed25519, AES-256, forward secrecy, no source addresses) | **Phase 3: built** — real Reticulum handshake tested across the LoRa emulator (`make e2e`, ADR-030) |
| Rogue mesh node | Cryptographic identity (Ed25519) | **Phase 3: built** — identity generated once with `rnid -g`, stored 0600, never logged; `ngpfi mesh peers` merges BATMAN-adv + Reticulum tables |
| Public Wi-Fi upstream snooping | Reticulum + WireGuard tunnel | **Phase 3: built** — overlay per node (`raw` / Tailscale / ZeroTier); the optimizer never routes traffic through a portal-present network (Phase 2, ADR-012) |
| Port scan from Internet | Default-deny firewall; no inbound | **Phase 0: built** — rendered nftables rulesets are default-deny on all interfaces (`TestGatewayFirewallDefaultDeny`); the ruleset is installed, not loaded, and must be activated by hand (`nft -f /etc/nftables.d/ngpfi.nft`) |
| Physical theft | Full-disk encryption; remote wipe | **Operator procedure, not code** — NGP-FI provisions no disk encryption and no remote wipe. Encrypt the gateway/edge disks at install time (LUKS on the gateway, device encryption on the phone) and keep the recovery keys off the node |
| DoS on gateway | Rate limits; connection tracking limits | **Partial — connection tracking only.** The rendered rulesets accept only `ct state established,related` and drop the rest, but no explicit rate-limit or connection-count rules are rendered. No rate-limit test exists. Do not claim rate limiting; add `limit rate` rules before exposing a gateway to hostile traffic |

## Trust boundaries

```
UNTRUSTED ──► Uplink ──► GATEWAY ──► Mesh (semi-trusted) ──► Service plane
                           │
                    firewall + NAT (no IDS)
```

The spec's §16.2 diagram shows an IDS on the gateway. **No IDS is
implemented.** No Suricata, Snort, or equivalent runs on any node,
and no IDS package is installed by any installer. The gateway's
protection is the default-deny nftables ruleset + NAT + the
per-tier health probes. Do not promise intrusion detection to an
operator; if one is wanted, install it by hand and add it to the
runbook.

- **Uplink (untrusted):** everything from the Internet side is
  untrusted. The gateway drops all inbound unsolicited traffic;
  only established/related + explicit port forwards pass.
- **Gateway (trust boundary):** the only node that touches the
  uplink. Policy routing, split DNS, DTN queue, deadmesh bridge.
- **Mesh (semi-trusted):** every mesh node holds a Reticulum
  identity, but a compromised mesh node can still observe mesh
  metadata (not plaintext — Reticulum encrypts end to end).
- **Service plane (trusted by the operator, isolated by the
  network):** Homedroid/Podroid/Termux apps on 10.20.20.0/24,
  reachable only by `*.mesh.local` names or explicit rules.

## Key handling

- **Reticulum identity** (`security.reticulum.identity_path`,
  default `/var/lib/ngpfi/reticulum`): generated once with the
  real `rnid -g` (deferred to first boot when no Reticulum tooling
  is present — the installer never fabricates one), stored `0600`,
  never logged. `ngpfi doctor` fails on a world/group-readable
  identity file (`security.identity-perms`).
- **No secrets in rendered artifacts — ever.** Artifacts reference
  secret files by path only, and that is tested
  (`TestNoSecretsInArtifacts`): WireGuard keys
  (`@WG_PRIVATE_KEY@` placeholder, key in
  `/var/lib/ngpfi/secrets/wg0.key` 0600), Tailscale auth keys
  (`/var/lib/ngpfi/secrets/tailscale.authkey` 0600), ZeroTier
  network IDs (substituted at install time), Meshtastic PSKs
  (base64 in `/var/lib/ngpfi/secrets/meshtastic.psk` 0600 — the
  installer refuses any rendered file containing a PSK value),
  Wi-Fi client network blocks
  (`/var/lib/ngpfi/secrets/wifi-client.conf` 0600), optimizer
  portal credentials (`uplink.optimizer.credentials_secret`, path
  only, 0600). No hardcoded credentials, keys, or IPs in source or
  images — CI runs a `gitleaks` scan on every push, and `make test`
  includes the secret scan.
- **API token** (`NGPFI_API_TOKEN`, env only, Phase 6, ADR-031):
  the daemon reads it from the environment at startup and never
  logs it, never renders it, never returns it. With a token set,
  every API endpoint except `GET /api/v1/health` and
  `GET /api/v1/openapi.yaml` requires
  `Authorization: Bearer <token>` (constant-time compare, 401
  otherwise). Without a token the API is loopback-only by default
  and the daemon logs a warning on a non-loopback bind. Rotate by
  restarting the daemon with a new value; there is no token
  storage, no token file, and no way to recover a lost token from
  the node.
- **Alert webhook token** (`NGPFI_ALERT_WEBHOOK_TOKEN`, env only,
  Phase 6, ADR-033): sent as an `Authorization: Bearer <token>`
  header on the change-only webhook POST. The token value and the
  URL are never logged. Do not put a secret in the webhook URL
  itself — use the header; a token in the query string is an
  operator error the code cannot fix.
- **No default credentials.** `ngpfi doctor` scans NGP-FI
  state/config for default-credential markers and fails if one is
  found (`security.default-credentials`). No component ships a
  default password, key, or token.

## Default posture (tested)

- Default-deny inbound on all interfaces (rendered rulesets;
  `TestGatewayFirewallDefaultDeny`).
- `ngpfi doctor` full check matrix (Phase 6): hardware (memory,
  disk, CPU), network interfaces, radios, power (incl. ACCA
  detection), perms/root, identity permissions, listening ports
  (telnet :23 fails), firewall tooling, split DNS, installed
  rulesets, Docker presence, default credentials, plus the Phase 5
  controller checks (inventory parses + matches the config node
  count, dashboards parse + have UIDs, alert rules, API
  reachability) — controller checks report Info, never Fail, on a
  node that is not a controller. Exit codes: 0 ok · 3 a check
  failed · 4 degraded (warnings only).
- `ngpfi validate` fails on `resale: true` without a populated
  `legal.authorization_ref` (tested: 10 malformed fixtures,
  including the resale case, are rejected; 3 valid examples +
  4 role profiles are accepted).
- API/UI: loopback by default; non-loopback binds are MGMT-VLAN-
  only behind the nftables rule (9100/tcp + 22/tcp from the MGMT
  subnet only) and require a token (ADR-031). The web UI sends the
  token from `localStorage` when present and ships no token.
- The services/logs/doctor API rows are read-only (ADR-032);
  `POST /api/v1/services/{name}/start|stop` answer 404 — service
  mutations stay CLI-only. There is no remote-execution endpoint
  anywhere in the API.
- DTN bundles are stored on the gateway queue directory
  (WAL + payload files, fsync on every record); operators are
  responsible for retention and deletion per local law (see
  `docs/legal-compliance.md`).

## What is NOT built (do not promise it)

- No IDS (see trust boundaries above).
- No rate-limiting rules (see threat model — connection tracking
  only).
- No node agent protocol: the controller knows a remote node only
  from mesh peers; a node with no mesh evidence is `unreachable`,
  never invented as healthy (ADR-029). This was the design in
  Phase 5 and is unchanged in Phase 6.
- No full-disk encryption or remote wipe (operator procedure).
- No real-keepalived proof: HA promotion within 10 s is proven by
  the sim measurement on the rendered `keepalived.conf` plus
  `keepalived -t` validation (ADR-025). Real multicast election,
  real VIP takeover, and real `notify_*` execution need real
  hardware — validation outstanding.
- DTN is a BPv7 subset (ADR-020): queue, scheduling, delivery log,
  and metrics are built; CBOR wire encoding, custody transfer,
  fragmentation/reassembly, expiry, Reticulum/LoRa carriage, and
  automatic capture of failed IP traffic are not.
- The optimizer never bypasses a captive portal and never uses
  anyone else's credentials (ADR-012, `docs/legal-compliance.md`).

## Audit checklist (Phase 6 — all green at Gate G6)

- [x] Threat-model test suite green (`make test`: firewall
  posture, identity-permission, no-secrets-in-artifacts tests).
- [x] Firewall-posture tests green (default-deny on gateway +
  edge renderers).
- [x] Secret-leakage scan clean (`gitleaks` 8.24.0, no leaks).
- [x] Dependency audit clean (`govulncheck` on Go 1.27.4, no
  reachable vulnerabilities).
- [x] `ngpfi doctor` full check matrix runs on a provisioned node
  (exit 0/3/4 per the matrix above).
- [x] Legal guardrail tested (`resale: true` without
  `legal.authorization_ref` fails validation).
- [ ] Release signatures: the signing flow is implemented and
  tested (`make release-sign`, `tests/integration/release-sign.sh`),
  but no release is signed until the releaser signs with their own
  key — see `SIGNING.md`. Until then, artifacts are checksummed
  but unsigned.
