# L3 — Homedroid

> **Status: Phase 1 — built.** One-click appliances (Jellyfin, Immich,
> Syncthing) as Docker containers on the service plane (10.20.20.0/24):
> Jellyfin 10.20.20.11, Immich 10.20.20.12, Syncthing 10.20.20.13.
> `ngpfi render` emits `services/homedroid/docker-compose.yml` for edge
> nodes with the `homedroid` service; `installers/install-edge.sh`
> installs it to `/var/lib/ngpfi/services/homedroid/docker-compose.yml`
> and validates it with `docker compose config` (never starts it).
> Images are upstream defaults — pin digests before a production
> rollout.
