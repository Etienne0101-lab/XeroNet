# API — NGP-FI CLI daemon + web UI

> **Status: Phase 0 scope stub.** The daemon and web UI land in Phase 5.
> This file records the intended shape so Phase 5 implements against a
> frozen contract, not a fresh design.

## Principles

- The CLI daemon exposes the same operations as the `ngpfi` CLI over
  HTTP on the controller node (loopback by default; TLS + token auth
  when bound to the MGMT VLAN).
- All endpoints return JSON: `{"status": "ok"|"degraded"|"error",
  "data": {...}, "message": "..."}` — the same envelope as `--json` CLI
  output.
- Exit-code semantics map to HTTP: 0 → 200, 2 → 422, 3 → 412, 4 → 200
  with `"status": "degraded"`.

## Endpoints (planned, Phase 5)

| Method | Path | CLI equivalent |
|---|---|---|
| GET | `/api/v1/version` | `ngpfi version` |
| GET | `/api/v1/health` | `ngpfi health` |
| GET | `/api/v1/uplink/status` | `ngpfi uplink status` |
| POST | `/api/v1/uplink/failover` `{"tier": "p2", "sticky": false}` | `ngpfi uplink failover` |
| GET | `/api/v1/mesh/peers` | `ngpfi mesh peers` |
| GET | `/api/v1/dtn/queue` | `ngpfi dtn queue` |
| POST | `/api/v1/dtn/flush` | `ngpfi dtn flush` |
| GET | `/api/v1/services` | `ngpfi services list` |
| POST | `/api/v1/services/{name}/start` | `ngpfi services start` |
| POST | `/api/v1/services/{name}/stop` | `ngpfi services stop` |
| GET | `/api/v1/logs?layer=L4` | `ngpfi logs` |
| GET | `/api/v1/doctor` | `ngpfi doctor` |
| GET | `/metrics` | Prometheus exposition format — **live since Phase 4** (daemon, loopback, default `127.0.0.1:9100`; DTN queue depth + oldest age + enqueued/flushed counters). The REST endpoints above are still Phase 5. |

## OpenAPI spec

The full OpenAPI 3.1 spec is generated from the daemon implementation in
Phase 5 and published here as `openapi.yaml`. It does not exist yet;
do not treat the table above as the spec.
