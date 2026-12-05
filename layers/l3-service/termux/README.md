# L3 — Termux

> **Status: Phase 1 — built.** Custom Linux services via proot-distro.
> `ngpfi render` emits `services/termux/proot-profile.sh` for edge
> nodes with the `termux` service (service-plane IP 10.20.20.31,
> `termux.mesh.local`); `installers/install-edge.sh` installs it to
> `/var/lib/ngpfi/services/termux/proot-profile.sh` and marks it
> executable. Run it INSIDE Termux on the edge node — it installs a
> proot Debian environment idempotently. It never runs on the gateway
> or in CI.
