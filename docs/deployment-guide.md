# Deployment Guide — NGP-FI

> **Status: Phase 1.** Gateway + edge provisioning is built and tested
> (see below). The failover daemon (Phase 2), mesh/overlay installers
> (Phase 3), DTN/deadmesh daemons (Phase 4), and controller plane
> (Phase 5) are not built yet; nothing here claims they work.

## Prerequisites

- Go 1.23+ toolchain (for building from source), or use a release tarball
  (Phase 6).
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

## Configure your deployment

```sh
./bin/ngpfi init --dir ngpfi-config     # scaffold ngpfi-config/ngpfi.yaml
# edit ngpfi-config/ngpfi.yaml: node ids, roles, uplinks, power mode
./bin/ngpfi validate ngpfi-config/ngpfi.yaml
./bin/ngpfi render ngpfi-config/ngpfi.yaml --out ./out
```

## Per-role install (Phase 1: gateway + edge built)

| Role | Installer | Phase |
|---|---|---|
| Gateway | `installers/install-gateway.sh` | Phase 1 — built |
| Edge (rooted phone) | `installers/install-edge.sh` | Phase 1 — built |
| Mesh Backbone (RPi) | `installers/install-mbn.sh` | Phase 3 |
| Controller | `installers/install-controller.sh` | Phase 5 |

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
8. Units installed but NOT enabled: `ngpfi-health-probe` (daemon lands
   Phase 2), `ngpfi-dtn-queue` and `ngpfi-deadmesh` (Phase 4).
9. Wi-Fi client interface (optional): only when the gateway config
   declares a `wlan` interface — installs
   `/etc/wpa_supplicant/wpa_supplicant-<iface>.conf` (disabled until
   the Phase 2 optimizer attaches it) and notes the operator step:
   network blocks go in `/var/lib/ngpfi/secrets/wifi-client.conf`
   (0600), never in config. A gateway without Wi-Fi hardware provisions
   cleanly (this step is skipped).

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
./bin/ngpfi uplink status   # active tier (live daemon, Phase 2)
make sim                    # sim self-tests + split-DNS/P3 e2e (when dnsmasq + dig exist)
make e2e                    # the split-DNS/P3 e2e test, hard requirement
```

## Upgrades

Re-render and re-apply; `ngpfi apply` is idempotent (only changed files
are written). Keep configs in version control; never edit rendered
artifacts by hand.
