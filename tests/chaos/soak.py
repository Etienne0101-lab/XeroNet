#!/usr/bin/env python3
"""NGP-FI chaos test: 30-minute failover soak (Phase 2, Gate G2 c).

Runs the REAL daemon for a full 30 minutes under a steady fault
(DePIN down AND all NYC Wi-Fi down, P2/P3/P4 up) and asserts zero
flapping: exactly one transition (P1->P2 at the start, after R2's 3
failed probes) and no tier change afterwards. Any further switch-to
event, any active-tier change, or a dead daemon fails the soak.

This script takes ~31 minutes wall-clock (setup + 1800 s of
observation). Do NOT shorten it: the gate requires the full soak.
Evidence is written to tests/chaos/soak-<timestamp>.md (committed)
plus a raw poll log tests/chaos/soak-<timestamp>.log (gitignored).
"""
import datetime
import os
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from chaos_lib import ChaosEnv, CheckFailed, check  # noqa: E402

SOAK_SECONDS = 1800
POLL_SECONDS = 10


def main():
    stamp = datetime.datetime.now().strftime("%Y%m%d-%H%M%S")
    repo_chaos = os.path.dirname(os.path.abspath(__file__))
    md_path = os.path.join(repo_chaos, f"soak-{stamp}.md")
    log_path = os.path.join(repo_chaos, f"soak-{stamp}.log")
    env = ChaosEnv()
    started = time.time()
    polls = []
    verdict = "FAIL"
    detail = ""
    try:
        env.start()
        env.reset()
        # Steady fault: P1 has no source left (DePIN down, all Wi-Fi
        # down). P2/P3/P4 stay up. Expect exactly one transition.
        env.tier_down("depin")
        env.wifi_down("nycmesh-1234")
        env.wifi_down("nycmesh-9876")
        env.wifi_down("linknyc")
        env.wait_active("P2", timeout=15)
        settle = time.time()
        check("soak setup: P1->P2 after R2 (3 failed probes)",
              env.transitions() == 1, f"transitions={env.transitions()}")
        with open(log_path, "w") as log:
            log.write(f"# soak poll log {stamp}\n")
            log.write(f"# settled on P2 at {datetime.datetime.now().isoformat()} "
                      f"after {settle - started:.1f}s of setup\n")
            end = settle + SOAK_SECONDS
            while time.time() < end:
                ps = env.probe_state()
                row = {
                    "t": datetime.datetime.now().isoformat(timespec="seconds"),
                    "elapsed_s": round(time.time() - settle, 1),
                    "active": ps.get("active"),
                    "transitions": ps.get("transitions"),
                    "p1_source": ps.get("p1_source"),
                    "dtn": ps.get("dtn_enabled"),
                    "daemon_alive": env.daemon_proc.poll() is None,
                }
                polls.append(row)
                log.write(f"{row}\n")
                log.flush()
                if row["active"] != "P2" or row["transitions"] != 1 or not row["daemon_alive"]:
                    raise CheckFailed(
                        f"soak violation at {row['t']}: active={row['active']} "
                        f"transitions={row['transitions']} daemon_alive={row['daemon_alive']}")
                time.sleep(POLL_SECONDS)
        check("30-minute soak: zero unforced transitions (still exactly 1)",
              env.transitions() == 1, f"transitions={env.transitions()}")
        check("soak end: still on P2", env.active() == "P2")
        check("daemon alive after 30 minutes", env.daemon_proc.poll() is None)
        switches = env.switch_events()
        check("ngpfi.log holds exactly 1 switch-to event (P1->P2)",
              len(switches) == 1 and switches[0].get("tier") == "P2",
              f"{len(switches)} switch events")
        verdict = "PASS"
        detail = (f"1800 s of steady faults, {len(polls)} polls, "
                  f"1 transition total (P1->P2 at start), 0 unforced transitions")
        print(f"\nSOAK PASS: {detail}")
        return 0
    except CheckFailed as e:
        detail = str(e)
        print(f"\nSOAK FAIL: {e}")
        return 1
    finally:
        finished = time.time()
        switches = []
        try:
            switches = env.switch_events()
        except Exception:
            pass
        with open(md_path, "w") as f:
            f.write(f"# NGP-FI Phase 2 soak — {stamp}\n\n")
            f.write(f"**Verdict: {verdict}**\n\n")
            f.write(f"- Started: {datetime.datetime.fromtimestamp(started).isoformat(timespec='seconds')}\n")
            f.write(f"- Finished: {datetime.datetime.fromtimestamp(finished).isoformat(timespec='seconds')}\n")
            f.write(f"- Observation window: {SOAK_SECONDS} s (30 minutes) after settling on P2\n")
            f.write(f"- Polls: {len(polls)} (every {POLL_SECONDS} s)\n")
            f.write(f"- Steady fault: DePIN down, all NYC Wi-Fi down (nycmesh-1234, nycmesh-9876, LinkNYC); P2/P3/P4 up\n")
            f.write(f"- Probe interval: 1 s (test override of the 30 s deployment default)\n")
            f.write(f"- Transitions: {polls[-1]['transitions'] if polls else 'n/a'} total "
                    f"(expect exactly 1: P1->P2 at the start)\n")
            f.write(f"- Switch-to events in ngpfi.log: {len(switches)}\n")
            for e in switches:
                f.write(f"  - {e.get('ts')} switch-to {e.get('tier')}: {e.get('detail')}\n")
            f.write(f"- Final active tier: {polls[-1]['active'] if polls else 'n/a'}\n")
            f.write(f"- Daemon alive at end: {polls[-1]['daemon_alive'] if polls else 'n/a'}\n")
            f.write(f"- Detail: {detail}\n")
            f.write(f"- Raw poll log: soak-{stamp}.log (gitignored working copy)\n")
        print(f"soak evidence: {md_path}")
        env.stop()


if __name__ == "__main__":
    sys.exit(main())
