# Chaos tests — NGP-FI

> **Status: Phase 0 — scope only.** Chaos tests land in Phase 2 (uplink
> failure at every tier; node kill; radio loss; reboot mid-queue), driven
> by `sim/uplink-fault-injector`. No chaos test exists yet, and none is
> skipped: there is no `t.Skip` anywhere in this repo for security or
> chaos tests, per spec §11. A missing chaos test is a missing gate, not
> a passed one.

Planned cases (Phase 2+):

1. `chaos/uplink-p1-down` — kill P1 via the fault injector; assert
   P1→P2 within 100 s, zero flapping in a 30-minute soak.
2. `chaos/uplink-cascade` — kill P1, P2, P3 in sequence; assert P4 entry,
   DTN auto-enable, and ordered flush on recovery.
3. `chaos/node-kill` — remove a mid-test MBN; assert peer tables converge.
4. `chaos/radio-loss` — drop the HaLow emulator link; assert LoRa path
   takes over (bandwidth drop, no outage).
5. `chaos/reboot-mid-queue` — hard-reboot the gateway with a non-empty DTN
   queue; assert bundles survive and flush in order (Phase 4).
