# Deployment Guide — NGP-FI

> **Status: Phase 6.** Gateway + edge provisioning, the failover
> daemon, the NYC Wi-Fi optimizer, the mesh/overlay installers, the
> DTN/deadmesh daemons (Phase 4), the controller plane (Phase 5),
> and the Phase 6 hardening (API token auth, read-only
> services/logs/doctor API rows, webhook bearer token, release
> signing) are built and tested (see below). Release tarballs are
> available (`dist/ngpfi-<version>-linux-amd64|arm64.tar.gz`,
> checksummed; signing is the releaser's one-line step — see
> `SIGNING.md`).

## Prerequisites

- Go 1.27.4 toolchain (for building from source), or use a release tarball
  (Phase 6 — `dist/ngpfi-0.7.0-phase6-linux-amd64|arm64.tar.gz`).
- A target machine per role (see `docs/hardware-bom.md`).
- Root/sudo on the target for installers.
- On the build/test host, `dnsmasq` + `dig` for the split-DNS e2e test
  (`make e2e`); `nft` for ruleset validation (falls back to a structural
  check where netlink is unavailable).

## Build from source (works now)

```sh
git clone https://github.com/Etienne0101-lab/XeroNet.git
cd XeroNet
make build
./bin/ngpfi doctor
./bin/ngpfi validate config/examples/single-node.yaml
./bin/ngpfi render config/examples/single-node.yaml --out ./out
make test
```

## Install from a release tarball (Phase 6)

```sh
tar xzf ngpfi-0.7.0-phase6-linux-amd64.tar.gz   # or -arm64
cd ngpfi-0.7.0-phase6
sha256sum -c SHA256SUMS
./ngpfi version            # reports 0.7.0-phase6
./ngpfi doctor
./ngpfi validate config/examples/single-node.yaml
sudo ./installers/install-gateway.sh --config my-network.yaml
```

The tarball carries the binary, `config/`, `installers/`, and
README/LICENSE/CHANGELOG/DECISIONS/SIGNING. If the release is
signed, verify first (`gpg --verify SHA256SUMS.asc SHA256SUMS`,
then `sha256sum -c SHA256SUMS` — see `SIGNING.md`); unsigned
releases are checksummed only, and `make release-sign` is the
releaser's one-line step. The fresh-install smoke test
(`tests/integration/fresh-install.sh`) proves a tarball installs
into a clean root: all four installers run, the binary validates
the bundled configs and renders deterministically.

## Configure your deployment

```sh
./bin/ngpfi init --dir ngpfi-config     # scaffold ngpfi-config/ngpfi.yaml
# edit ngpfi-config/ngpfi.yaml: node ids, roles, uplinks, power mode
./bin/ngpfi validate ngpfi-config/ngpfi.yaml
./bin/ngpfi render ngpfi-config/ngpfi.yaml --out ./out
```

## Per-role install (Phase 3: gateway + edge + MBN built)

| Role | Installer | Phase |
|---|---|---|
| Gateway | `installers/install-gateway.sh` | Phase 1 — built |
| Edge (rooted phone) | `installers/install-edge.sh` | Phase 1 — built |
| Mesh Backbone (RPi) | `installers/install-mbn.sh` | Phase 3 — built |
| Controller | `installers/install-controller.sh` | Phase 5 — built |

All installers are idempotent and support `--dry-run` and `--root <dir>`
(sandbox: every target path is prefixed with the root, so a real run
under `--root` never touches the live system):

```sh
sudo ./installers/install-gateway.sh --dry-run
sudo ./installers/install-gateway.sh --config my-network.yaml
sudo ./installers/install-edge.sh --config my-network.yaml
```

### Gateway install (what it does)

1. Preflight directories (`/var/lib/ngpfi`, `/etc/ngpfi`, secrets `0700`).
2. `ngpfi apply --config <file>` — renders and installs artifacts to
   their real destinations (UCI bundle, nftables ruleset, split DNS,
   policy-routing tables, units, Prometheus config).
3. OpenWrt image handling: with `--image <file> [--image-sha256 <hex>]`
   the image is verified and recorded; the installer never flashes —
   flash with `dd` by hand. Without `--image`, build one per
   `layers/l2-router/openwrt-x86/README.md` (Image Builder).
4. UCI bundle validation (`config`/`option`/`list` lines); on a live
   OpenWrt host it is imported with `uci import network`, otherwise it
   applies at first boot via `/etc/uci-defaults/50-ngpfi`.
5. Policy-routing tables (`/etc/iproute2/rt_tables.d/ngpfi.conf`:
   100 depin, 101 tvws, 102 cell, 103 lora) + live `ip rule` installs.
6. nftables ruleset validation (`nft -c -f`; structural check where
   netlink is unavailable). The ruleset is installed, NOT loaded —
   activate by hand: `nft -f /etc/nftables.d/ngpfi.nft`.
7. Split DNS validation (`dnsmasq --test`).
8. Units installed but NOT enabled: `ngpfi-dtn-queue` and
   `ngpfi-deadmesh` (Phase 4). `ngpfi-health-probe` is a REAL daemon
   in Phase 2 — still not enabled by the installer (ADR-010). Enable
   it by hand once provisioned (see "Starting the daemon" below).
9. Wi-Fi client interface (optional): only when the gateway config
   declares a `wlan` interface — installs
   `/etc/wpa_supplicant/wpa_supplicant-<iface>.conf` and notes the
   operator steps: network blocks go in
   `/var/lib/ngpfi/secrets/wifi-client.conf` (0600), never in config;
   if a portal needs automated re-auth, its credentials go in a
   separate secret file referenced as
   `uplink.optimizer.credentials_secret` (see "NYC deployment notes").
   A gateway without Wi-Fi hardware provisions cleanly (this step is
   skipped).
10. L5 overlay (Phase 3): validates the rendered overlay artifacts
    under `etc/ngpfi/<node>/overlay/` (`wg0.conf`,
    `tailscale-up.sh`, or `zerotier-join.sh`, per
    `security.wireguard_overlay`) and prints the operator steps.
    Nothing is activated — see "L5 overlay" below.
11. DTN hook (Phase 4): installs `dtn-hook.sh` to
    `/usr/local/lib/ngpfi/dtn-hook.sh` (0755, copy-if-changed).
12. HA notify (Phase 5): installs `ngpfi-ha-notify` to
    `/usr/local/bin/ngpfi-ha-notify` (0755, copy-if-changed) — the
    script keepalived calls on MASTER/BACKUP/FAULT transitions; it
    writes `ha-state.json` in the state dir.
13. keepalived (Phase 5): only when `keepalived.conf` was installed
    by `ngpfi apply` — i.e. a 2-gateway deployment. On a live
    non-`--root` run as root it installs the package
    (`apt-get install keepalived` / `opkg install keepalived`);
    otherwise it logs the manual install command and never fails.
    It validates the rendered conf with `keepalived -t -f` when the
    binary exists, else structurally (vrrp_instance /
    virtual_router_id / virtual_ipaddress present, no auth
    directives). The unit is installed, never enabled (ADR-010) —
    enable by hand on both gateways once provisioned:
    `systemctl enable --now ngpfi-keepalived.service`. Manual
    fallback (no package manager, or `--root` run): install
    keepalived by hand, copy `/etc/keepalived/keepalived.conf`
    from the rendered output, run `keepalived -t -f
    /etc/keepalived/keepalived.conf`, then enable the unit.

### Controller install (what it does)

```sh
sudo ./installers/install-controller.sh --config my-network.yaml
```

1. Preflight directories (`/var/lib/ngpfi`,
   `$NGPFI_STATE_DIR/inventory`, `$NGPFI_STATE_DIR/dashboards`,
   `/etc/ngpfi`, `/etc/prometheus/rules.d`, Grafana provisioning
   dirs, `/etc/systemd/system`).
2. Render + install: `ngpfi render --config <file>` (the binary
   from `NGPFI_BIN` or `./bin/ngpfi`), copy the config to
   `/etc/ngpfi/ngpfi.yaml`, install `inventory.json` +
   `playbook.yml` to `$NGPFI_STATE_DIR/inventory/`, the two
   dashboards to `$NGPFI_STATE_DIR/dashboards/`, and
   `alert-rules.yml` to `/etc/prometheus/rules.d/ngpfi.yml`.
3. Grafana provisioning: datasource `ngpfi-prom` (Prometheus at
   http://localhost:9090) + dashboard provider pointing at the
   live `$NGPFI_STATE_DIR/dashboards` directory.
4. `promtool check rules /etc/prometheus/rules.d/ngpfi.yml` when
   promtool is available (fatal on failure; a warning when it is
   absent).
5. `ngpfi-controller.service` (`ngpfi daemon --controller --config
   /etc/ngpfi/ngpfi.yaml`) — installed, never enabled (ADR-010).

Install order for the controller (Phase 5): render →
`install-controller.sh` → install the Grafana + Prometheus
packages by hand (Phase 5 ships config only — the operator
installs the packages, O-3) → place provisioning + rules (the
installer does this) → `systemctl enable --now
ngpfi-controller.service` + Prometheus + Grafana.

Multi-node scrape: the gateway daemon must bind its metrics
endpoint on its mgmt IP so the controller's Prometheus can reach
it — run the gateway daemon with `--metrics-addr
<mgmt-ip>:9100` (e.g. `10.20.99.1:9100` for gn-01). The
rendered controller nftables ruleset allows 9100/tcp + 22/tcp
from the MGMT subnet only (default-deny otherwise). If the
controller and the gateway are the same host (collapsed mode),
loopback `127.0.0.1:9100` is enough. If you need the UI/API on a
non-loopback bind, set `NGPFI_API_TOKEN` on the daemon first:
every API endpoint except `GET /api/v1/health` and
`GET /api/v1/openapi.yaml` then requires
`Authorization: Bearer <token>` (401 otherwise). Without a token
the API is loopback-only by default, and the daemon logs a warning
if it binds non-loopback without one. The web UI sends the token
from `localStorage` when present; the loopback + SSH port-forward
fallback needs no token.

Enable order for a 5-node deployment: provision gateways first,
then MBNs, then the edge node, and the controller **last** —
after the gateways report healthy (`ngpfi uplink status` shows
P1 active on gn-01). The controller's health aggregation reports
remote nodes as `unreachable` until mesh evidence exists, so
enabling it first would only produce a degraded health view.

### MBN install (what it does)

```sh
sudo ./installers/install-mbn.sh --config my-network.yaml
```

1. Preflight directories (`/var/lib/ngpfi`, `/etc/ngpfi`,
   `/etc/reticulum`, secrets + identities `0700`).
2. `ngpfi apply --config <file>` — renders and installs the MBN
   artifacts (`batman-adv.conf`, `halow.conf`,
   `meshtastic-channel.yaml`, `reticulum.conf`,
   `gate-advertisement.conf`, `mesh-up.sh`,
   `ngpfi-reticulum.service`, plus the overlay artifact when the
   node declares one).
3. HaLow + BATMAN-adv: validates `halow.conf` (interface `halow0`,
   mesh `ngpfi-mesh`) and every line of `batman-adv.conf` against
   the `batctl` command grammar. A missing HaLow interface is a
   warning, not a failure — the config is installed and the §9
   emulator is the test stand-in.
4. Mesh bring-up script: installs `mesh-up.sh` to
   `/usr/local/bin/ngpfi-mesh-up` (0755), syntax-checked with
   `sh -n`, **never run** (ADR-010). Run it by hand after
   provisioning: `sh /usr/local/bin/ngpfi-mesh-up`.
5. LoRa + Meshtastic: validates the channel config (LONG_FAST, US)
   and refuses any file that renders a PSK value — the PSK lives in
   `/var/lib/ngpfi/secrets/meshtastic.psk` (base64, 0600) and is
   substituted at install time. A missing `/dev/ttyUSB0` is a
   warning, not a failure.
6. Reticulum: installs the rendered config to
   `/etc/reticulum/config` and generates the node identity once with
   the real `rnid -g`, stored 0600 at
   `security.reticulum.identity_path` (default
   `/var/lib/ngpfi/reticulum`), never logged. If no Reticulum
   tooling is present, generation is deferred to first boot and the
   installer says so plainly — it never fabricates a file. The rnsd
   unit (`ngpfi-reticulum.service`) is installed but NOT enabled;
   enable it by hand once provisioned:
   `systemctl enable --now ngpfi-reticulum.service`.
7. LoRa serial bridge: installs
   `layers/l1-mesh/lora/lora-serial-bridge.py` to
   `/usr/local/bin/ngpfi-lora-bridge` (0755, `py_compile`-checked) —
   the real-hardware counterpart of the sim bridge.
8. Gate advertisement: reports whether this node advertises
   Internet reachability (`gate_advertise: true` + `gw_mode server`
   when it has an uplink, `false` + `off` otherwise).

### L5 overlay (what it does)

The overlay is selected per node by `security.wireguard_overlay`
(`tailscale`, `zerotier`, `raw`, or `none`). `ngpfi render` emits
one artifact per gateway node; `install-gateway.sh` step 10
validates it and prints the operator steps. Nothing is activated by
an installer (ADR-010).

| Overlay | Rendered artifact | Operator steps (by hand) |
|---|---|---|
| raw WireGuard | `overlay/wg0.conf` (`@WG_PRIVATE_KEY@` placeholder, overlay /32 from the top of the mesh /16) | 1) `wg genkey > /var/lib/ngpfi/secrets/wg0.key` (0600) 2) `sh layers/l5-overlay/wireguard/install.sh --artifact <wg0.conf> --key-file /var/lib/ngpfi/secrets/wg0.key` 3) `wg-quick up wg0` |
| Tailscale | `overlay/tailscale-up.sh` (`--authkey-file /var/lib/ngpfi/secrets/tailscale.authkey --advertise-routes=<mesh subnet> --accept-dns=false`) | 1) put the auth key in `/var/lib/ngpfi/secrets/tailscale.authkey` (0600) 2) `sh layers/l5-overlay/wireguard/install-tailscale.sh --script <up script> --authkey-file <authkey file>` 3) `sh <up script>` |
| ZeroTier | `overlay/zerotier-join.sh` (`zerotier-cli join @ZEROTIER_NETWORK_ID@`) | 1) `sh layers/l5-overlay/zerotier/install.sh --script <join script> --network-id <16-hex>` 2) `zerotier-cli join <16-hex>` |

No paid dependency: Tailscale free tier or self-hosted headscale
(`--login-server` on the up script); ZeroTier free tier; raw
WireGuard needs nothing. DTN is hooks only in Phase 3 (see
`layers/l5-overlay/dtn/hooks.md`) — the daemon lands in Phase 4.

## Starting the daemon

The failover daemon is installed by the gateway installer but never
enabled (ADR-010). Start it by hand:

```sh
sudo systemctl enable --now ngpfi-health-probe.service
./bin/ngpfi uplink status            # active tier, per-tier latency, P1 source
./bin/ngpfi uplink status --json     # machine-readable
./bin/ngpfi logs -f                  # follow the structured event log
```

What the daemon does every probe interval (30 s by default,
`uplink.probe_interval_s`): reloads persisted state (a CLI
`ngpfi uplink failover <tier>` is picked up within one interval),
scans the optimizer, probes every tier (ICMP x2 + HTTP 204 + DNS;
healthy at >= 2 of 4), feeds results into the failover state machine,
and performs the returned actions — routing switch, DTN flag,
structured event. Manual override: `ngpfi uplink failover <tier>`
expires after 1 h unless `--sticky`.

State files (default `~/.local/state/ngpfi`, override with
`--state-dir` or `NGPFI_STATE_DIR`): `failover-state.json`,
`probe-state.json`, `optimizer-state.json`,
`portal-attestations.json`, `routing-model.json`, `dtn-enabled`
(marker, present exactly while on P4), `ngpfi.log`.

Run it in the foreground for testing (sim backend — no radios, no
root needed):

```sh
./bin/ngpfi daemon --prober sim --routing sim --probe-interval 1 \
  --fault-injector http://127.0.0.1:8901 --config my-network.yaml
```

## NYC deployment notes (optimizer)

Where this applies: New York City, where NYC Mesh community nodes
(nycmesh.net) and NYC public free Wi-Fi (LinkNYC kiosks) are in
range of the gateway. The optimizer is a P1-class source alongside
DePIN (ADR-012): it wins the P1 path when its score (signal,
latency, loss, usable bandwidth) beats the DePIN reference of 70, or
whenever DePIN is down.

Hardware the gateway needs: a Wi-Fi client interface — a radio that
can run as a station (`wlan0` in the examples; declare it as
`interfaces.wlan` on the gateway node and enable the optimizer with
`uplink.optimizer: {enabled: true, wifi_interface: wlan0}`). The
radio must support the 2.4/5 GHz bands the local nodes use; a USB
Wi-Fi adapter with an external antenna is the usual choice for a
mini-PC gateway. No Wi-Fi hardware = the optimizer has nothing to
attach to (`ngpfi validate` warns, and the daemon runs without it).

Operator steps:

1. Add the network blocks for the SSIDs you may join to
   `/var/lib/ngpfi/secrets/wifi-client.conf` (0600). Never put an
   SSID or key in the deployment config or a rendered artifact.
2. When a network shows a captive portal, complete the
   authentication yourself (browser/phone), then record it:
   `ngpfi optimizer portal-clear <network-id>`. The daemon
   re-verifies with an HTTP 204 check before the network becomes
   eligible. Traffic NEVER routes through a portal-present network.
3. Automated re-auth is off by default. Enable it only with
   operator-supplied credentials in a separate secret file
   (`uplink.optimizer.credentials_secret`) and only where the
   network's terms permit client use. `ngpfi validate` warns when
   `portal_auto_auth` is set without that file.
4. Check the optimizer's decision any time:
   `ngpfi optimizer status` (or `--json` for the Phase 5 dashboards).

Legal: client use per each network's terms only; no resale of the
connection; no unauthorized access. See `docs/legal-compliance.md`
(NYC Mesh / public Wi-Fi section) before serving third parties.

### Edge install (what it does)

1. Preflight directories + service-plane directories.
2. `ngpfi apply --config <file>` — VirtualAP artifacts (hostapd,
   dnsmasq, nftables, profile) + L3 service-plane files.
3. Validation: hostapd keys present (and no rendered passphrase),
   nftables ruleset, split DNS (`dnsmasq --test`).
4. Service plane: Homedroid/Podroid compose files are validated with
   `docker compose config` (never started — start them on the node with
   `docker compose up -d`); the Termux proot profile is marked
   executable (run it inside Termux on the node).

## Apply: real destinations, plan, dry-run

`ngpfi apply` writes rendered artifacts to their real destinations
(ADR-007) — `/etc/nftables.d/`, `/etc/dnsmasq.d/`, `/etc/ngpfi/`,
`/etc/systemd/system/`, `/var/lib/ngpfi/services/`, and so on:

```sh
./bin/ngpfi apply my-network.yaml --root /tmp/sandbox   # test/sandbox root
./bin/ngpfi apply my-network.yaml --root /               # live system (needs root)
./bin/ngpfi apply my-network.yaml --plan                 # preview with diffs, no writes
./bin/ngpfi apply my-network.yaml --dry-run              # same, explicit
./bin/ngpfi apply my-network.yaml --target opnsense      # OPNsense config.xml instead of UCI
./bin/ngpfi apply my-network.yaml --dir ./staging        # Phase 0 staging layout (kept)
```

Apply is idempotent (only changed files are written; a second run
reports 0 changed). Two artifacts may share a destination only when
their bytes are identical (the deployment-wide `split-dns.conf`); a
real collision fails loudly instead of flipping the file.

## Split DNS

`*.mesh.local` resolves from the service plane (10.20.20.0/24) on both
the gateway and the edge node, from the same `split-dns.conf` drop-in
(`/etc/dnsmasq.d/ngpfi-split-dns.conf`). Per-app names resolve too
(`jellyfin.mesh.local` → 10.20.20.11, `adguard.mesh.local` →
10.20.20.21, `termux.mesh.local` → 10.20.20.31). Everything else goes
to the configured upstream; an explicit upstream is pinned with
`no-resolv` + `strict-order`, and upstream `system` means
`/etc/resolv.conf`. Local names resolve even when every uplink is down
— proven by `tests/e2e/split-dns-and-uplink.py` (`make e2e`).

Verify on a provisioned node:

```sh
dig @127.0.0.1 homedroid.mesh.local    # -> 10.20.20.11
dig @127.0.0.1 foo.mesh.local          # -> 10.20.20.1 (wildcard)
```

## Verify a deployment

```sh
./bin/ngpfi doctor          # preflight: hardware, radios, power, perms, split DNS, rulesets
./bin/ngpfi health          # node + uplink health (controller plane, Phase 5)
./bin/ngpfi uplink status   # live daemon state: active tier, latency, P1 source, transitions
./bin/ngpfi optimizer status  # NYC Wi-Fi candidates, scores, selection, portal actions
make sim                    # sim self-tests + split-DNS/P3 e2e (when dnsmasq + dig exist)
make e2e                    # the split-DNS/P3 e2e test, hard requirement
make chaos                  # failover cascade + NYC Wi-Fi chaos tests (~1 min)
make soak                   # 30-minute no-flap soak (~31 min; do not shorten)
```

## Upgrades

Re-render and re-apply; `ngpfi apply` is idempotent (only changed files
are written). Keep configs in version control; never edit rendered
artifacts by hand.
