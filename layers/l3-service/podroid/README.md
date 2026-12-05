# L3 — Podroid

> **Status: Phase 1 — built.** Standard Docker containers (AdGuard,
> Uptime Kuma, Vaultwarden) on the service plane (10.20.20.0/24):
> AdGuard 10.20.20.21, Uptime Kuma 10.20.20.22, Vaultwarden 10.20.20.23.
> `ngpfi render` emits `services/podroid/docker-compose.yml` for edge
> nodes with the `podroid` service; `installers/install-edge.sh`
> installs and validates it. Vaultwarden holds secrets: set its admin
> token via the service secret file, never in the compose file (§7.3).
