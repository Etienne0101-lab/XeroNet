# Deployment Guide — NGP-FI

> **Status: Phase 0 scope stub.** Bare-metal → running steps land with the
> phase that builds each role's installer. What works today is the
> build/validate/render path below; nothing else here is claimed working.

## Prerequisites

- Go 1.23+ toolchain (for building from source), or use a release tarball
  (Phase 6).
- A target machine per role (see `docs/hardware-bom.md`).
- Root/sudo on the target for installers.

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

## Per-role install (Phase 1+)

| Role | Installer | Phase |
|---|---|---|
| Gateway | `installers/install-gateway.sh` | Phase 1 |
| Edge (rooted phone) | `installers/install-edge.sh` | Phase 1 |
| Mesh Backbone (RPi) | `installers/install-mbn.sh` | Phase 3 |
| Controller | `installers/install-controller.sh` | Phase 5 |

All installers are idempotent and support `--dry-run`:

```sh
sudo ./installers/install-gateway.sh --dry-run
sudo ./installers/install-gateway.sh
```

Phase 0 note: the installers currently perform preflight + directory
setup only. Do not run them expecting a working gateway yet.

## Verify a deployment

```sh
./bin/ngpfi doctor          # preflight: hardware, radios, power, perms
./bin/ngpfi health          # node + uplink health (controller plane, Phase 5)
./bin/ngpfi uplink status   # active tier (live daemon, Phase 2)
```

## Upgrades

Re-render and re-apply; `ngpfi apply` is idempotent (only changed files
are written). Keep configs in version control; never edit rendered
artifacts by hand.
