# L2 — Gateway HA (VRRP / keepalived)

> **Status: Phase 3 — promotion path simulated + measured.** The
> keepalived.conf template is real (it runs unchanged under keepalived);
> the election itself is modelled by `sim/ha-simulator/keepalived_sim.py`
> (RFC 3768: advert interval, master-down interval, priority, preempt).
> Schema-level HA config + `ngpfi render` support land in Phase 5; the
> 10 s promotion target is formally a G5 gate and is re-verified there.

## Files

- `keepalived.conf.tmpl` — the VRRP instance config (one per gateway;
  `{{STATE}}` / `{{PRIORITY}}` differ per node). No `auth_pass` block:
  VRRP authentication is plaintext-equivalent and buys nothing on a
  trusted L2 mesh segment; the election is protected by the nftables
  ruleset instead (see ADR-016).
- `sim/ha-simulator/keepalived_sim.py` — the election model + HTTP
  control API (`/status`, `/nodes/{id}/kill|start`, `/reset`).
- `sim/topology/gateway-ha.yml` — the `x-ngpfi-ha` section the sim reads.
- `tests/chaos/ha-promotion.py` — kills the MASTER, measures the
  promotion time, reports it against the 10 s G5 target (reported,
  not claimed, in Phase 3).

## Promotion timing (measured, Phase 3)

With `advert_int 1` and BACKUP priority 90, the master-down interval is
3 × 1 + (256 − 90)/256 ≈ 3.65 s, so promotion lands at ~3.7–4.7 s wall
clock. The exact measured number comes from the chaos test run — see
`tests/chaos/ha-promotion.py` output, not this file.

## Operator steps (real keepalived)

1. Install keepalived on each gateway (`apt install keepalived` /
   OpenWrt `opkg install keepalived`).
2. Render one config per gateway from the template (MASTER priority
   100, BACKUP 90) and install to `/etc/keepalived/keepalived.conf`.
3. `systemctl enable --now keepalived` — the installer never enables
   it (ADR-010).
4. Watch `ngpfi-ha-notify` events (Phase 5 wires them into the uplink
   state machine; until then they log only).
