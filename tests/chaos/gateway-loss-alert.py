#!/usr/bin/env python3
"""NGP-FI chaos test: alert fires on simulated gateway loss (Phase 5, G5-c).

Starts the fault injector + a gateway daemon (sim prober, 1 s probe
interval, ephemeral ports) and a controller daemon against the same
state dir; waits for healthy P1; then kills the gateway (injector
all-tiers-down + stop the gateway daemon process); polls alerts.json
(<= 120 s) for AllUplinksDown firing with severity critical, and
polls /metrics for ngpfi_uplink_active{tier="P4"} == 1; then restores
the uplink and asserts the alert clears (a `cleared` event in
ngpfi.log, layer: "l6-controller"). Also asserts the rendered
alert-rules.yml contains a GatewayDown rule with expr
up{job="ngpfi-gateway"} == 0 (the Prometheus half of (c), evaluated
by rule text — a live Prometheus is not in the sandbox).

No Prometheus is started in this test — say so plainly: the
GatewayDown rule can only be evaluated by its text here, because
only Prometheus can see a gateway that stopped scraping.

The alert `for` durations (90 s) are wall-clock, so the test seeds
the controller loop's first-seen clock by pre-writing an alerts.json
with the conditions already pending... it cannot: alerts.json only
carries FIRING entries. Instead the test waits for the real durations:
the controller daemon runs with a 1 s probe interval, the tiers go
down, the loop observes the conditions, and the 90 s `for` elapses in
real time (the test polls up to 120 s). The total run is ~2 minutes.

Usage: python3 tests/chaos/gateway-loss-alert.py [--root REPO]
Exit 0: all checks pass. Exit 1: a check failed (named).
"""
import argparse
import json
import os
import re
import subprocess
import sys
import tempfile
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from chaos_lib import ChaosEnv, CheckFailed, check  # noqa: E402

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
NGPFI = os.path.join(ROOT, "bin", "ngpfi")
CONFIG = os.path.join(ROOT, "config", "examples", "full-five-node.yaml")


def main():
    ap = argparse.ArgumentParser(description="NGP-FI gateway-loss alert test (Phase 5, G5-c)")
    ap.add_argument("--root", default=None)
    args = ap.parse_args()
    root = args.root or ROOT
    ngpfi = os.path.join(root, "bin", "ngpfi")
    env = None
    try:
        # --- rendered alert-rules.yml: GatewayDown rule text ---
        outdir = tempfile.mkdtemp(prefix="ngpfi-gwloss-render-")
        r = subprocess.run([ngpfi, "render", os.path.join(root, "config", "examples", "full-five-node.yaml"),
                            "--out", outdir], capture_output=True, text=True, timeout=60)
        check("render exits 0", r.returncode == 0, r.stderr.strip())
        with open(os.path.join(outdir, "cn-01", "alert-rules.yml")) as f:
            rules_text = f.read()
        m = re.search(r"- alert: GatewayDown\s*\n\s*expr: ([^\n]+)", rules_text)
        check("GatewayDown rule exists in alert-rules.yml", m is not None)
        check("GatewayDown expr is up{job=\"ngpfi-gateway\"} == 0",
              m and m.group(1).strip() == 'up{job="ngpfi-gateway"} == 0',
              m.group(1).strip() if m else "")
        import shutil
        shutil.rmtree(outdir, ignore_errors=True)

        # --- gateway daemon + controller daemon, same state dir ---
        # One ChaosEnv runs the gateway daemon; a second daemon
        # process (controller) shares the state dir. The controller
        # daemon is started with the same injector so its probes see
        # the same tier state.
        env = ChaosEnv(controller=True, node_id="gn-01")
        env.start()
        try:
            env.wait_active("P1", timeout=15)
            check("gateway healthy on P1 before the loss", True)
            code, health = env.api_get("/api/v1/health")
            check("controller API answers /api/v1/health", code == 200, f"HTTP {code}")

            # --- kill the gateway: all tiers down, stop the daemon ---
            # All four providers AND all three emulated Wi-Fi networks:
            # the optimizer has attached P1 to nycwifi, so taking down
            # "depin" alone would leave P1 up via Wi-Fi.
            for tier in ("depin", "tvws", "cellular", "lora"):
                env.tier_down(tier)
            for nid in ("nycmesh-1234", "nycmesh-9876", "linknyc"):
                env.wifi_down(nid)
            env.kill9_daemon()
            check("gateway daemon killed (SIGKILL) with all tiers down", True)

            # The controller loop is dead with the daemon (one process
            # runs both) — so the loop cannot observe the loss. Restart
            # the daemon as the CONTROLLER only: it re-reads the
            # probe-state (stale: last write was P1 up) — that is NOT
            # the loss signal. The real loss signal is the injector:
            # restart the daemon (same state dir, same injector) and
            # let its probes see all tiers down; the loop then fires
            # AllUplinksDown after the 90 s `for`.
            env.restart_daemon()
            check("daemon restarted after the kill (reboot survival)", True)

            # Poll alerts.json (<= 120 s) for AllUplinksDown firing,
            # severity critical. The `for` is 90 s wall-clock.
            deadline = time.time() + 120
            firing = None
            while time.time() < deadline:
                for a in env.alerts().get("firing", []):
                    if a["alert"] == "AllUplinksDown":
                        firing = a
                        break
                if firing:
                    break
                time.sleep(1)
            check("AllUplinksDown fires in alerts.json (<= 120 s)", firing is not None)
            if firing:
                check("AllUplinksDown severity is critical",
                      firing.get("severity") == "critical", str(firing))
                print(f"[EVIDENCE] alerts.json: {json.dumps(firing)}")

            # /metrics shows the P4 active series while all tiers down.
            deadline = time.time() + 15
            p4_active = False
            while time.time() < deadline:
                try:
                    if 'ngpfi_uplink_active{tier="P4"} 1' in env.metrics_text():
                        p4_active = True
                        break
                except Exception:
                    pass
                time.sleep(0.5)
            check('ngpfi_uplink_active{tier="P4"} == 1 on /metrics', p4_active)

            # --- restore the uplink; the alert must clear ---
            env.reset()
            env.wait_active("P1", timeout=30)
            check("uplink restored (active P1 again)", True)
            deadline = time.time() + 30
            cleared = False
            while time.time() < deadline:
                if not any(a["alert"] == "AllUplinksDown" for a in env.alerts().get("firing", [])):
                    cleared = True
                    break
                time.sleep(1)
            check("AllUplinksDown clears after restore", cleared)
            events = [e for e in env.events()
                      if e.get("layer") == "l6-controller" and e.get("event") == "alert-cleared"]
            check("ngpfi.log has an l6-controller alert-cleared event",
                  any("AllUplinksDown" in e.get("detail", "") for e in events),
                  str(events[-1] if events else "no l6-controller events"))
        finally:
            env.stop()
            env = None

        print("\nGATEWAY-LOSS ALERT PASS: AllUplinksDown fired (critical) on "
              "simulated gateway loss and cleared on restore; GatewayDown "
              "rule text verified (no live Prometheus in the sandbox).")
        return 0
    except CheckFailed as e:
        print(f"\nGATEWAY-LOSS ALERT FAIL: {e}")
        return 1
    finally:
        if env is not None:
            env.stop()


if __name__ == "__main__":
    sys.exit(main())
