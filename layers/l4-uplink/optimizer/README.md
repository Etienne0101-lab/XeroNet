# L4 — Optimizer (NYC free mesh Wi-Fi uplink)

> **Status: Phase 2 built (ADR-012 decided).** Discovery, scoring, and selection of NYC free mesh Wi-Fi (NYC Mesh nodes, LinkNYC kiosks) as a P1-class source alongside DePIN. Implementation: `cli/internal/optimizer` (scoring + scanners), driven by `cli/internal/daemon`.

## What it does

- **Discovers** free Wi-Fi networks as a Wi-Fi client (`iw` scan + `wpa_cli` attach on a real gateway; sim scanner against the fault injector's `/wifi` endpoints in the harness). Edge Nodes with a Wi-Fi client interface reuse the same scanner interface.
- **Scores** each candidate 0–100 (signal 30 / latency 25 / loss 15 / usable bandwidth 30). Eligibility floors: portal not present, signal >= -85 dBm, bandwidth >= 256 kbps, network up. Down or portal-blocked networks score 0.
- **Selects** the best eligible network. It wins the P1 path when its score beats the DePIN reference (**70**), or whenever DePIN is down. A P1 source switch is logged (`p1-source-changed`), not a failover transition; strict priority (R3) and hysteresis (R4) apply to P1 as a whole.
- **Captive portals:** detected by an HTTP 204 check. A portal-present network NEVER carries traffic; the auth step is surfaced via `ngpfi optimizer status` and `optimizer-state.json` (`portal_action_required`). `ngpfi optimizer portal-clear <id>` records the operator's clearance (sim: clears the modelled portal; real: attestation in `portal-attestations.json`, daemon re-verifies with the 204 check). Automated re-auth only with operator-supplied credentials via a secret file, and only where the network's terms permit.
- **State:** `optimizer-state.json` is the JSON hook the Phase 5 dashboards/alerts consume (candidates, scores, selection, decision, portal action, attestations).

## Legal guardrails

Client use per each network's terms only; no resale; no unauthorized access; portals never bypassed; no one else's credentials. See `docs/legal-compliance.md` (NYC Mesh / public Wi-Fi section). `ngpfi validate` warns (does not fail) when `portal_auto_auth` is set without a credentials secret file.

## Sim

Fault-injector `/wifi` endpoints (nycmesh-1234, LinkNYC with a portal that starts present, nycmesh-9876), emulator profiles `nycmesh-wifi` / `linknyc`, topology `sim/topology/nyc-wifi.yml`. Gated by `tests/chaos/nyc-wifi.py` (`make chaos`).
