# Hardware BOM — NGP-FI

> **Status: Phase 6 verified.** Prices are the spec's estimates
> (NGP-FI-WP-001 §6/§18/§20), not live quotes. Verify pricing and
> availability before ordering; sourcing notes land with the phase that
> installs each role. No hardware was purchased or validated in
> Phase 6 — every price below is still an estimate, stated honestly
> as one.

## Edge Node (EN) — ~$50–100 (used phone)

| Component | Specification | Notes |
|---|---|---|
| Compute | ARM64 Android phone, ≥ 4 GB RAM | Rooted (Magisk) for VirtualAP |
| Radios | Wi-Fi 2.4/5 GHz (AP), optional LoRa USB | Wi-Fi must support AP mode |
| Storage | 64–256 GB + microSD | Homedroid/Podroid volumes |
| Power | USB-C PD, bypass-charging preferred | Else ACCA 60–80 % cap |

## Gateway Node (GN) — legacy PC

| Component | Minimum | Recommended |
|---|---|---|
| CPU | x86-64 dual-core | Quad-core i3/i5 |
| RAM | 2 GB | 8 GB |
| Storage | 8 GB SSD | 128 GB SSD |
| NIC | 2× Gigabit | 4× Gigabit (WAN/LAN/MESH/MGMT) |
| Power | 10 W idle (thin client) | 25 W (SFF) |

## Mesh Backbone Node (MBN) — ~$80–150 per hop

| Component | Specification |
|---|---|
| SBC | Raspberry Pi 4/5 or equivalent |
| HaLow radio | Morse Micro 802.11ah HAT (sub-GHz) |
| LoRa radio | Heltec / RAK3172 / SX1262 board |
| Antennas | 5 dBi omni (HaLow), 3 dBi (LoRa), mast-mounted |

## Controller Node (CN)

| Component | Specification |
|---|---|
| Compute | Mini PC / Raspberry Pi 4 |
| Power | 4–10 W |

## Power & longevity

- Never run a phone battery at 100 % under load 24/7.
- Bypass charging → ACCA (pause 75 % / resume 70 %) → smart plug
  60–80 % charge window → accept shortened battery life.
- Thermal: hard, ventilated, non-flammable surface; ambient < 30 °C;
  no stacking.

## Phase cost estimates (spec §18)

| Phase | CAPEX | OPEX/mo |
|---|---|---|
| 0 PoC | $150 | $0–30 (cellular) |
| 1 Mesh core | +$300 | $0 |
| 2 HaLow backbone | +$500 | $0 |
| 3 Resilient uplink | +$400 | $0–20 |
| 4 Multi-node production | +$400–1,000 | $0–40 |
