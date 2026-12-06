#!/usr/bin/env python3
"""NGP-FI chaos test: full uplink cascade (Phase 2, Gate G2 a).

Kills P1, P2, P3 in sequence and asserts the strict-priority cascade
P1->P2->P3->P4 within R2 timings (3 failed probes at 1 s intervals),
DTN auto-enable on P4 (R5), then recovery in reverse with R4 hysteresis
(5 good probes before preemption — 4 good probes must NOT preempt),
and zero unforced transitions at the end (no flapping).

Timings are asserted, not just final state: each switch must land
between the R2/R4 threshold and a 15 s upper bound, and the hysteresis
hold is checked explicitly at +3 s after each recovery.
"""
import os
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from chaos_lib import ChaosEnv, CheckFailed, check  # noqa: E402


def switch_time(env, tier):
    """Timestamp of the switch-to event for tier (None if absent)."""
    for e in env.switch_events():
        if e.get("tier") == tier:
            return e["ts"]
    return None


def main():
    env = ChaosEnv()
    try:
        env.start()
        env.reset()
        env.wait_active("P1", timeout=10)
        check("starts on P1 (via NYC Wi-Fi, score beats DePIN ref)",
              env.probe_state().get("p1_source") == "nycwifi",
              str(env.probe_state().get("p1_source")))
        check("routing model points at wlan0 while P1 is via Wi-Fi",
              env.routing_model().get("iface") == "wlan0",
              str(env.routing_model()))

        # --- cascade down ---
        t0 = time.time()
        env.tier_down("depin")
        # P1 is carried by Wi-Fi here, so killing DePIN alone must NOT
        # switch tiers: P1 stays up via the optimizer's network.
        time.sleep(4)
        check("killing DePIN alone does NOT switch tiers (P1 rides Wi-Fi)",
              env.active() == "P1", f"active={env.active()}")
        # Now kill the Wi-Fi path too: P1 has no source left.
        env.wifi_down("nycmesh-1234")
        env.wifi_down("nycmesh-9876")
        env.wifi_down("linknyc")
        env.wait_active("P2", timeout=15)
        dt = time.time() - t0
        check("P1->P2 within R2 timing (3 failed probes, then switch)",
              2.0 <= dt <= 15, f"{dt:.1f}s")
        check("exactly 1 transition so far", env.transitions() == 1,
              f"transitions={env.transitions()}")

        t0 = time.time()
        env.tier_down("tvws")
        env.wait_active("P3", timeout=15)
        dt = time.time() - t0
        check("P2->P3 within R2 timing", 2.0 <= dt <= 15, f"{dt:.1f}s")
        check("exactly 2 transitions so far", env.transitions() == 2,
              f"transitions={env.transitions()}")

        t0 = time.time()
        env.tier_down("cellular")
        env.wait_active("P4", timeout=15)
        dt = time.time() - t0
        check("P3->P4 within R2 timing", 2.0 <= dt <= 15, f"{dt:.1f}s")
        check("exactly 3 transitions so far", env.transitions() == 3,
              f"transitions={env.transitions()}")
        check("R5: DTN auto-enabled on entering P4",
              env.probe_state().get("dtn_enabled") is True)
        check("R5: dtn-enabled marker file exists", env.dtn_enabled())
        check("routing model records P4/lora",
              env.routing_model().get("active_tier") == "P4"
              and env.routing_model().get("table") == "lora",
              str(env.routing_model()))

        # --- recovery with hysteresis (R4) ---
        def recover(tier, expect):
            t0 = time.time()
            env.tier_up(tier)
            # 4 good probes must NOT preempt: still on the lower tier
            # at +3 s after the recovery.
            time.sleep(3)
            check(f"R4: 4 good {tier} probes do NOT preempt (still {env.active()})",
                  env.active() != expect, f"active={env.active()}")
            env.wait_active(expect, timeout=10)
            dt = time.time() - t0
            check(f"R4: {tier} preempts after 5 good probes ({expect})",
                  3.5 <= dt <= 12, f"{dt:.1f}s")

        recover("cellular", "P3")
        check("exactly 4 transitions so far", env.transitions() == 4,
              f"transitions={env.transitions()}")
        check("DTN disabled after leaving P4",
              env.probe_state().get("dtn_enabled") is False
              and not env.dtn_enabled())
        recover("tvws", "P2")
        check("exactly 5 transitions so far", env.transitions() == 5,
              f"transitions={env.transitions()}")
        # P1 recovers via Wi-Fi (DePIN is still down): bring the mesh
        # network back and P1 must preempt from it.
        t0 = time.time()
        env.wifi_up("nycmesh-1234")
        time.sleep(3)
        check("R4: 4 good Wi-Fi probes do NOT preempt P1 yet",
              env.active() == "P2", f"active={env.active()}")
        env.wait_active("P1", timeout=10)
        dt = time.time() - t0
        check("P1 preempts via NYC Wi-Fi after 5 good probes",
              3.5 <= dt <= 12, f"{dt:.1f}s")
        check("P1 source is nycwifi after recovery",
              env.probe_state().get("p1_source") == "nycwifi")
        check("exactly 6 transitions total", env.transitions() == 6,
              f"transitions={env.transitions()}")

        # --- no flapping: steady state, zero further transitions ---
        before = env.transitions()
        time.sleep(5)
        check("zero unforced transitions in 5 s of steady state",
              env.transitions() == before, f"{before} -> {env.transitions()}")
        switches = env.switch_events()
        check("ngpfi.log holds exactly 6 switch-to events",
              len(switches) == 6, f"{len(switches)} events")
        check("every switch-to event carries a tier + detail",
              all(e.get("tier") and e.get("detail") for e in switches))
        check("daemon still alive at the end",
              env.daemon_proc.poll() is None)

        print(f"\nCHAOS CASCADE PASS: 6 transitions, P1->P2->P3->P4->P3->P2->P1, "
              f"DTN on P4 only, hysteresis held, zero flapping")
        return 0
    except CheckFailed as e:
        print(f"\nCHAOS CASCADE FAIL: {e}")
        return 1
    finally:
        env.stop()


if __name__ == "__main__":
    sys.exit(main())
