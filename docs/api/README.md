# API — NGP-FI CLI daemon + web UI

> **Status: Phase 6: implemented.** The daemon, REST API, and web
> UI below are built and tested. The services/logs/doctor rows are
> read-only and live (ADR-032); `POST /api/v1/services/{name}/start|stop`
> stay CLI-only and answer 404. Token auth is built (ADR-031):
> with `NGPFI_API_TOKEN` set, every endpoint except
> `GET /api/v1/health` and `GET /api/v1/openapi.yaml` requires
> `Authorization: Bearer <token>` (401 otherwise).

## Principles

- The CLI daemon exposes the same operations as the `ngpfi` CLI over
  HTTP on the controller node (loopback by default; TLS + token auth
  when bound to the MGMT VLAN).
- All endpoints return JSON: `{"status": "ok"|"degraded"|"error",
  "data": {...}, "message": "..."}` — the same envelope as `--json` CLI
  output.
- Exit-code semantics map to HTTP: 0 → 200, 2 → 422, 3 → 412, 4 → 200
  with `"status": "degraded"`.

## Endpoints (Phase 5 — implemented unless marked Deferred)

| Method | Path | CLI equivalent | Status |
|---|---|---|---|
| GET | `/api/v1/version` | `ngpfi version` | Implemented (Phase 5) |
| GET | `/api/v1/health` | `ngpfi health` | Implemented (Phase 5) |
| GET | `/api/v1/uplink/status` | `ngpfi uplink status` | Implemented (Phase 5) |
| POST | `/api/v1/uplink/failover` `{"tier": "p2", "sticky": false}` | `ngpfi uplink failover` | Implemented (Phase 5) |
| GET | `/api/v1/mesh/peers` | `ngpfi mesh peers` | Implemented (Phase 5) |
| GET | `/api/v1/dtn/queue` | `ngpfi dtn queue` | Implemented (Phase 5) |
| POST | `/api/v1/dtn/flush` | `ngpfi dtn flush` | Implemented (Phase 5) |
| GET | `/api/v1/optimizer/status` | `ngpfi optimizer status` | Implemented (Phase 5) |
| GET | `/api/v1/deadmesh/status` | `ngpfi deadmesh status` | Implemented (Phase 5) |
| GET | `/api/v1/alerts` | `ngpfi controller alerts` | Implemented (Phase 5) |
| GET | `/api/v1/controller/inventory` | `ngpfi controller inventory` | Implemented (Phase 5) |
| GET | `/api/v1/ha/status` | `ha-state.json` | Implemented (Phase 5) |
| GET | `/api/v1/openapi.yaml` | — | Implemented (Phase 5) |
| GET | `/api/v1/services` | `ngpfi services list` | Implemented (Phase 6, read-only — ADR-032) |
| POST | `/api/v1/services/{name}/start` | `ngpfi services start` | CLI-only — 404 (ADR-032) |
| POST | `/api/v1/services/{name}/stop` | `ngpfi services stop` | CLI-only — 404 (ADR-032) |
| GET | `/api/v1/logs?layer=L4` | `ngpfi logs` | Implemented (Phase 6, read-only — ADR-032) |
| GET | `/api/v1/doctor` | `ngpfi doctor` | Implemented (Phase 6, read-only — ADR-032) |
| GET | `/metrics` | Prometheus exposition format — **live since Phase 4** (daemon, loopback, default `127.0.0.1:9100`; DTN queue depth + oldest age + enqueued/flushed counters). Phase 5 adds the §4 `ngpfi_*` series on the same endpoint (see `docs/architecture.md`). | Implemented |

The web UI is served at `/` (static SPA, embedded in the binary,
no Node/build step): five sections — Uplink, Optimizer, DTN,
Deadmesh, Alerts — polling the API every 5 s. A failed fetch renders
"unavailable (daemon state: <error>)" per section.

## OpenAPI spec

The full OpenAPI 3.1 spec is published here as `openapi.yaml`
(hand-written minimal spec, exact handler shapes only — there is no
framework to generate from, and a hand-written spec that matches the
handlers line-for-line is more honest than a generated one that
drifts). It is pinned byte-identical to the spec embedded in the
binary by `cli/internal/api/api_test.go`.
