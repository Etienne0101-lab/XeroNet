#!/usr/bin/env python3
"""NGP-FI chaos test: NYC free mesh Wi-Fi uplink (Phase 2, Gate G2 b).

Covers failover TO and FROM the NYC Wi-Fi uplink, the captive-portal
gate (portal-present-but-unauthenticated must NEVER carry traffic;
portal-cleared must flow), and score-driven P1 source switching
(Wi-Fi wins P1 when its score beats the DePIN reference of 70, falls
back to DePIN when degraded below it).

Scenario (1 s probes, R2 = 3 fails, R4 = 5 good probes):
  a. P1 rides NYC Mesh (nycmesh-1234, score ~78 > 70); routing via wlan0.
  b. DePIN down: P1 stays P1 via Wi-Fi (no tier transition).
  c. All Wi-Fi down + DePIN down: P1 fails -> P2 (failover FROM Wi-Fi).
  d. nycmesh-1234 back up, DePIN still down: P1 recovers via Wi-Fi
     (failover TO Wi-Fi) after R4 hysteresis.
  e. Only LinkNYC up, portal PRESENT, DePIN down: P1 stays down, P2
     carries traffic; optimizer selects nothing; LinkNYC is never
     attached; routing never points at it.
  f. Operator clears the portal via `ngpfi optimizer portal-clear`:
     P1 recovers via LinkNYC (score ~90), traffic flows via wlan0.
  g. LinkNYC degraded (score ~36 < 70) + DePIN back up: P1 source
     falls back to DePIN (routing via eth0), no tier transition.
  h. LinkNYC restored: P1 source returns to Wi-Fi (score ~90 > 70).
"""
import os
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from chaos_lib import ChaosEnv, CheckFailed, check  # noqa: E402


def selected(env):
    return env.optimizer_state().get("selected")


def p1_source(env):
    return env.probe_state().get("p1_source")


def wifi_by_id(env, nid):
    for n in env.wifi_state():
        if n["id"] == nid:
            return n
    return None


def main():
    env = ChaosEnv()
    try:
        env.start()
        env.reset()
        env.wait_active("P1", timeout=10)

        # --- (a) P1 rides NYC Mesh ---
        check("optimizer selects nycmesh-1234 (best eligible score)",
              selected(env) == "nycmesh-1234", f"selected={selected(env)}")
        check("P1 source is nycwifi (score ~78 beats DePIN ref 70)",
              p1_source(env) == "nycwifi")
        check("routing model points at wlan0",
              env.routing_model().get("iface") == "wlan0",
              str(env.routing_model()))
        check("LinkNYC is NOT attached (portal present)",
              wifi_by_id(env, "linknyc").get("attached") is False)
        check("portal action is surfaced for LinkNYC",
              (env.optimizer_state().get("portal_action_required") or {}).get("network") == "linknyc")
        t0_transitions = env.transitions()

        # --- (b) DePIN down: P1 stays P1 via Wi-Fi ---
        env.tier_down("depin")
        time.sleep(5)
        check("DePIN down: no tier transition, P1 still rides Wi-Fi",
              env.active() == "P1" and env.transitions() == t0_transitions,
              f"active={env.active()} transitions={env.transitions()}")
        check("P1 source still nycwifi", p1_source(env) == "nycwifi")

        # --- (c) all Wi-Fi down too: failover FROM Wi-Fi to P2 ---
        env.wifi_down("nycmesh-1234")
        env.wifi_down("nycmesh-9876")
        env.wifi_down("linknyc")
        env.wait_active("P2", timeout=15)
        check("all Wi-Fi down + DePIN down: P1 -> P2",
              env.transitions() == t0_transitions + 1,
              f"transitions={env.transitions()}")
        check("routing model leaves wlan0 for P2 (eth0)",
              env.routing_model().get("iface") == "eth0",
              str(env.routing_model()))

        # --- (d) Wi-Fi back: failover TO Wi-Fi ---
        env.wifi_up("nycmesh-1234")
        env.wait_active("P1", timeout=15)
        check("nycmesh-1234 back: P1 recovers via Wi-Fi",
              p1_source(env) == "nycwifi")
        check("routing model back on wlan0",
              env.routing_model().get("iface") == "wlan0")

        # --- (e) portal-present LinkNYC must NEVER carry traffic ---
        env.wifi_down("nycmesh-1234")
        env.wifi_down("nycmesh-9876")
        env.wifi_up("linknyc")  # up, but portal still present
        env.wait_active("P2", timeout=15)
        check("only portal-present LinkNYC up: P1 stays down, P2 carries traffic",
              env.active() == "P2")
        check("optimizer selects NOTHING while the only network is portal-blocked",
              selected(env) in ("", None), f"selected={selected(env)}")
        check("LinkNYC is never attached while its portal is unauthenticated",
              wifi_by_id(env, "linknyc").get("attached") is False)
        check("routing model does NOT point at the portal-blocked network",
              env.routing_model().get("iface") == "eth0",
              str(env.routing_model()))
        check("portal action still surfaced for LinkNYC",
              (env.optimizer_state().get("portal_action_required") or {}).get("network") == "linknyc")

        # --- (f) operator clears the portal: traffic flows ---
        r = env.run_cli("optimizer", "portal-clear", "linknyc",
                        "--fault-injector", f"http://127.0.0.1:{env.port}")
        check("ngpfi optimizer portal-clear linknyc exits 0",
              r.returncode == 0, r.stderr.strip())
        # The daemon merges the CLI-written attestation file into
        # optimizer-state.json on its next cycle (<= 1 probe interval).
        env.wait_for(lambda: "linknyc" in (env.optimizer_state().get("portal_attestations") or {}),
                     timeout=5, desc="portal-clear attestation merged into optimizer state")
        check("portal-clear records an operator attestation", True)
        env.wait_active("P1", timeout=15)
        check("portal cleared: P1 recovers via LinkNYC",
              p1_source(env) == "nycwifi" and selected(env) == "linknyc",
              f"p1_source={p1_source(env)} selected={selected(env)}")
        check("LinkNYC is attached after clearing",
              wifi_by_id(env, "linknyc").get("attached") is True)
        check("routing model points at wlan0 after portal clear",
              env.routing_model().get("iface") == "wlan0")

        # --- (g) degrade LinkNYC below the DePIN reference: P1 falls back ---
        env.tier_up("depin")
        env.wifi_degrade("linknyc", latency_ms=400, loss_pct=30, bandwidth_kbps=500)
        env.wait_for(lambda: p1_source(env) == "depin", timeout=10,
                     desc="P1 source falls back to DePIN when Wi-Fi scores below 70")
        check("degraded Wi-Fi (~36) loses P1 to healthy DePIN",
              env.routing_model().get("iface") == "eth0",
              str(env.routing_model()))
        check("no tier transition on a P1 source switch (still P1)",
              env.active() == "P1")

        # --- (h) restore LinkNYC: P1 source returns to Wi-Fi ---
        env.wifi_degrade("linknyc", latency_ms=20, loss_pct=0, bandwidth_kbps=50000)
        env.wait_for(lambda: p1_source(env) == "nycwifi", timeout=10,
                     desc="P1 source returns to Wi-Fi when its score beats 70 again")
        check("restored LinkNYC (~90) wins P1 back",
              env.routing_model().get("iface") == "wlan0")

        check("daemon still alive at the end", env.daemon_proc.poll() is None)
        print("\nCHAOS NYC-WIFI PASS: failover to/from Wi-Fi, portal gate holds "
              "(present = no traffic, cleared = traffic), score-driven P1 source")
        return 0
    except CheckFailed as e:
        print(f"\nCHAOS NYC-WIFI FAIL: {e}")
        return 1
    finally:
        env.stop()


if __name__ == "__main__":
    sys.exit(main())
