#!/usr/bin/env python3
"""NGP-FI radio emulator (spec §9) — Phase 0 skeleton.

Userspace UDP proxy profiles impersonating HaLow, LoRa, and cellular links
with configurable bandwidth / latency / loss. Phase 0 implements the
profile definitions, validation, and delay/loss model (pure functions,
self-tested); the actual UDP proxy loop lands in Phase 1, when the mesh
topologies need it.

Profiles:
  halow    2-10 Mbps,   5-20 ms,   0-2% loss   (802.11ah + BATMAN-adv hop)
  lora     ~1 kbps,     1-30 s,    5-20% loss  (SX1262 / Meshtastic flooding)
  cellular 5-50 Mbps,   30-80 ms,  0-1% loss   (NAT'd uplink, injectable outages)

Usage:
  python3 emulator.py --self-test
  python3 emulator.py --profile lora --listen 127.0.0.1:9001 --forward 127.0.0.1:9002
"""
import argparse
import random
import sys

PROFILES = {
    "halow": {"bandwidth_kbps": (2000, 10000), "latency_ms": (5, 20), "loss_pct": (0, 2)},
    "lora": {"bandwidth_kbps": (1, 1), "latency_ms": (1000, 30000), "loss_pct": (5, 20)},
    "cellular": {"bandwidth_kbps": (5000, 50000), "latency_ms": (30, 80), "loss_pct": (0, 1)},
}


def validate_profile(name):
    """Return (profile, errors). A profile is invalid if any range is inverted."""
    p = PROFILES.get(name)
    if p is None:
        return None, [f"unknown profile {name!r} (want one of {sorted(PROFILES)})"]
    errs = []
    for key, (lo, hi) in p.items():
        if lo > hi:
            errs.append(f"{name}.{key}: range inverted ({lo} > {hi})")
        if lo < 0:
            errs.append(f"{name}.{key}: negative lower bound ({lo})")
    return p, errs


def should_drop(loss_pct, rng=None):
    """Loss model: drop a packet with probability loss_pct/100."""
    rng = rng or random
    return rng.random() * 100 < loss_pct


def transit_time_ms(profile, size_bytes, rng=None):
    """Modelled one-way transit time for a packet of size_bytes."""
    rng = rng or random
    lo, hi = profile["latency_ms"]
    latency = rng.uniform(lo, hi)
    bw_lo, bw_hi = profile["bandwidth_kbps"]
    bw = rng.uniform(bw_lo, bw_hi)
    # serialization delay: bytes -> bits -> ms at kbps
    serial_ms = (size_bytes * 8) / max(bw, 0.001)
    return latency + serial_ms


def self_test():
    import random as _r
    rng = _r.Random(42)
    for name in PROFILES:
        p, errs = validate_profile(name)
        assert not errs, f"{name}: {errs}"
    _, errs = validate_profile("bogus")
    assert errs, "unknown profile must be rejected"
    # LoRa must be orders of magnitude slower than HaLow (model sanity).
    lora = PROFILES["lora"]
    halow = PROFILES["halow"]
    t_lora = transit_time_ms(lora, 220, rng)
    t_halow = transit_time_ms(halow, 220, rng)
    assert t_lora > 100 * t_halow, f"LoRa ({t_lora:.0f} ms) not >> HaLow ({t_halow:.2f} ms)"
    # Loss model: 0% never drops, 100% always drops.
    assert not should_drop(0, rng)
    assert should_drop(100, rng)
    # ~20% loss over a large sample lands within tolerance.
    drops = sum(1 for _ in range(10000) if should_drop(20, rng))
    assert 1700 < drops < 2300, f"loss model off: {drops}/10000 at 20%"
    print("radio-emulator: self-test OK")
    return 0


def main():
    ap = argparse.ArgumentParser(description="NGP-FI radio emulator (Phase 0 skeleton)")
    ap.add_argument("--profile", choices=list(PROFILES), default="halow")
    ap.add_argument("--listen", default="127.0.0.1:9001")
    ap.add_argument("--forward", default="127.0.0.1:9002")
    ap.add_argument("--self-test", action="store_true")
    args = ap.parse_args()
    if args.self_test:
        return self_test()
    profile, errs = validate_profile(args.profile)
    if errs:
        print("invalid profile:", "; ".join(errs), file=sys.stderr)
        return 2
    print(f"radio-emulator: profile={args.profile} listen={args.listen} forward={args.forward}")
    print("NOTE: the UDP proxy loop lands in Phase 1; this skeleton validates profiles only.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
