# L4 — deadmesh

> **Status: Phase 4 built.** The SOCKS5 bridge is real
> (`cli/internal/deadmesh`): minimal RFC 1928, no-auth, CONNECT-only,
> active only on P4, daemon-managed, drained on deactivation (ADR-021).

## Protocol

- SOCKS5 greeting, no-auth only (a client offering only auth gets
  `0xFF`, no acceptable methods).
- CONNECT only. Other commands → `0x07` (command not supported);
  UDP ASSOCIATE → `0x07`. ATYP `0x01` (IPv4), `0x03` (domain),
  `0x04` (IPv6). Dial timeout 10 s.
- The dialer is pluggable (default: direct TCP dial). A mesh
  transport binding is a Phase 5 seam — the protocol handling does
  not change when it lands.

## Activation policy (R5, ADR-021)

The bridge is installed but INACTIVE until P4, and never the default
path while P1–P3 are healthy. Policy is enforced in code:

- `deadmesh.Start` returns `ErrNotP4` unless the caller says the
  active tier is P4.
- `ngpfi deadmesh serve` refuses (exit 3) unless
  `failover-state.json` says P4.
- The failover daemon starts the bridge on `dtn-enabled` and stops
  it on `dtn-disabled` with a 5 s drain (in-flight sessions finish,
  then force-close).
- `ngpfi uplink failover p4 --activate-deadmesh` pins P4, polls ≤ 10 s
  for the daemon-managed bridge, and serves in the foreground only
  when no daemon manages it (the `deadmesh.service` unit file's
  `Restart=always` covers that case).

State: `<state-dir>/deadmesh-state.json` (listening address, active
flag, tier, session count) + `deadmesh.lock` (flock).

## Operating notes

- Listen address defaults to `127.0.0.1:1080` (loopback only — the
  bridge is a last-resort path for local clients, never an open
  proxy). Override with `--listen` / `--deadmesh-listen` /
  `NGPFI_DEADMESH_LISTEN`.
- `ngpfi deadmesh status` reports active/inactive, listening
  address, tier, and session count.
- `deadmesh.service` is installed but NOT enabled (ADR-010) — the
  failover daemon manages activation; do not enable it by hand on a
  node that runs the daemon.
- Tested: `cli/internal/deadmesh` unit tests (relay via IPv4 and
  domain ATYP, BIND/UDP-ASSOCIATE/auth rejection, state file,
  drain-on-stop), `cli/internal/daemon`
  `TestDaemonDTNFlushAndDeadmesh` (bridge up on P4, drained and
  inactive on recovery), and `tests/chaos/dtn-deadmesh.py`.
