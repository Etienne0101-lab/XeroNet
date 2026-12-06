#!/usr/bin/env python3
"""NGP-FI chaos test: gateway-HA standby promotion (Phase 3, ADR-016).

Kills the MASTER gateway mid-test and MEASURES how long the BACKUP
takes to promote and take the virtual IP, driving the real VRRP model
(sim/ha-simulator/keepalived_sim.py) against the real keepalived.conf
template (layers/l2-router/gateway-ha/keepalived.conf.tmpl).

The 10 s promotion target is formally a G5 gate: this test REPORTS
the measured time honestly and re-verifies it in Phase 5 — it does
NOT claim G5 here. The test passes when promotion happens and the
time is recorded; a measurement above 10 s is printed as ABOVE TARGET
and still passes (the gate it belongs to has not run yet).

Expected shape with advert_int 1 s and BACKUP priority 90:
master-down interval = 3 x 1 + (256-90)/256 = ~3.65 s, so promotion
lands at ~3.7-4.7 s wall clock.

Usage: python3 tests/chaos/ha-promotion.py [--root REPO]
Exit 0: promotion measured. Exit 1: a check failed (named).
"""
import argparse
import json
import os
import re
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
HA_SIM = os.path.join(ROOT, "sim", "ha-simulator", "keepalived_sim.py")
TOPOLOGY = os.path.join(ROOT, "sim", "topology", "gateway-ha.yml")
TEMPLATE = os.path.join(ROOT, "layers", "l2-router", "gateway-ha", "keepalived.conf.tmpl")

G5_PROMOTION_TARGET_S = 10.0


def _free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return port


def http(method, port, path, body=None):
    url = f"http://127.0.0.1:{port}{path}"
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(url, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    with urllib.request.urlopen(req, timeout=5) as r:
        return json.loads(r.read() or b"{}")


class CheckFailed(AssertionError):
    pass


def check(name, ok, detail=""):
    print(f"[{'PASS' if ok else 'FAIL'}] {name}" + (f" — {detail}" if detail else ""))
    if not ok:
        raise CheckFailed(f"{name} — {detail}")


def render_keepalived_conf(template_path, node_id, state, priority, virtual_ip, vr_id, advert_int, interface):
    """Render the real keepalived.conf template ({{PLACEHOLDER}}
    substitution, the same convention as the render package) and
    validate it structurally: balanced braces, the vrrp_instance
    block, and every required keyword present."""
    with open(template_path) as f:
        text = f.read()
    subs = {"NODE_ID": node_id, "STATE": state, "PRIORITY": str(priority),
            "VIRTUAL_IP": virtual_ip, "VIRTUAL_ROUTER_ID": str(vr_id),
            "ADVERT_INT": str(advert_int), "INTERFACE": interface}
    for k, v in subs.items():
        text = text.replace("{{" + k + "}}", v)
    if "{{" in text:
        raise CheckFailed(f"keepalived.conf for {node_id} has unsubstituted placeholders")
    if text.count("{") != text.count("}"):
        raise CheckFailed(f"keepalived.conf for {node_id} has unbalanced braces")
    for want in ("vrrp_instance", "virtual_router_id", "priority", "advert_int",
                 "virtual_ipaddress", virtual_ip, "preempt", "notify_master"):
        if want not in text:
            raise CheckFailed(f"keepalived.conf for {node_id} missing {want!r}")
    # No VRRP auth directive (ADR-016): VRRP authentication is
    # plaintext-equivalent, so the election is protected by nftables
    # instead. This checks for a real directive at line start — the
    # template's comment explaining WHY there is no auth block
    # mentions auth_pass by name and must not trip the check.
    if re.search(r"(?m)^\s*auth_pass\b", text) or re.search(r"(?m)^\s*auth_type\b", text):
        raise CheckFailed("keepalived.conf must not carry auth_pass/auth_type directives (plaintext-equivalent, ADR-016)")
    return text


def main():
    ap = argparse.ArgumentParser(description="NGP-FI gateway-HA promotion test (Phase 3)")
    ap.add_argument("--root", default=None)
    args = ap.parse_args()
    root = args.root or ROOT
    port = _free_port()
    tmp = tempfile.mkdtemp(prefix="ngpfi-ha-chaos-")
    proc = None
    try:
        # --- the rendered keepalived.conf is real: render + validate it
        # for both gateways before the sim runs ---
        master_conf = render_keepalived_conf(
            os.path.join(root, "layers", "l2-router", "gateway-ha", "keepalived.conf.tmpl"),
            "gn-01", "MASTER", 100, "10.20.0.1", 51, 1, "eth2")
        backup_conf = render_keepalived_conf(
            os.path.join(root, "layers", "l2-router", "gateway-ha", "keepalived.conf.tmpl"),
            "gn-02", "BACKUP", 90, "10.20.0.1", 51, 1, "eth2")
        check("keepalived.conf renders + validates for MASTER gn-01 (priority 100)",
              "state MASTER" in master_conf and "priority 100" in master_conf)
        check("keepalived.conf renders + validates for BACKUP gn-02 (priority 90)",
              "state BACKUP" in backup_conf and "priority 90" in backup_conf)
        check("both configs share one virtual IP + router id",
              "10.20.0.1/16" in master_conf and "10.20.0.1/16" in backup_conf
              and "virtual_router_id 51" in master_conf and "virtual_router_id 51" in backup_conf)

        log = open(os.path.join(tmp, "ha-sim.log"), "w")
        proc = subprocess.Popen(
            [sys.executable, os.path.join(root, "sim", "ha-simulator", "keepalived_sim.py"),
             "--topology", os.path.join(root, "sim", "topology", "gateway-ha.yml"),
             "--port", str(port)],
            stdout=log, stderr=subprocess.STDOUT)
        deadline = time.time() + 10
        while True:
            if proc.poll() is not None:
                raise CheckFailed("ha sim exited at startup")
            try:
                http("GET", port, "/status")
                break
            except Exception:
                if time.time() > deadline:
                    raise CheckFailed("ha sim did not start")
                time.sleep(0.2)

        st = http("GET", port, "/status")
        check("initial MASTER is gn-01 and holds the VIP",
              st["master"] == "gn-01" and st["nodes"]["gn-01"]["holds_vip"] is True,
              str(st["nodes"]))

        # --- kill the MASTER and measure the promotion ---
        t0 = time.time()
        http("POST", port, "/nodes/gn-01/kill")
        promoted_at = None
        deadline = time.time() + 30
        while time.time() < deadline:
            st = http("GET", port, "/status")
            if st["master"] == "gn-02" and st["nodes"]["gn-02"]["holds_vip"] is True:
                promoted_at = time.time()
                break
            time.sleep(0.1)
        if promoted_at is None:
            raise CheckFailed("BACKUP gn-02 never promoted after MASTER kill (30 s)")
        promotion_s = promoted_at - t0
        check("BACKUP gn-02 promotes to MASTER and takes the VIP",
              st["master"] == "gn-02" and st["nodes"]["gn-02"]["holds_vip"] is True,
              f"promotion took {promotion_s:.2f}s")
        # The measurement, reported honestly (G5 target is 10 s; the
        # target belongs to Phase 5, not this gate).
        if promotion_s <= G5_PROMOTION_TARGET_S:
            print(f"[MEASURED] standby promotion: {promotion_s:.2f}s "
                  f"(G5 target {G5_PROMOTION_TARGET_S:.0f}s — inside target; "
                  f"re-verify in Phase 5 against real keepalived)")
        else:
            print(f"[MEASURED] standby promotion: {promotion_s:.2f}s "
                  f"(ABOVE the G5 target {G5_PROMOTION_TARGET_S:.0f}s — reported, "
                  f"not hidden; re-verify in Phase 5 against real keepalived)")
        check("promotion is bounded (sanity: under 30 s)",
              promotion_s <= 30, f"{promotion_s:.2f}s")

        # --- preempt: the MASTER returns and retakes the VIP ---
        http("POST", port, "/nodes/gn-01/start")
        deadline = time.time() + 10
        while time.time() < deadline:
            st = http("GET", port, "/status")
            if st["master"] == "gn-01" and st["nodes"]["gn-01"]["holds_vip"] is True:
                break
            time.sleep(0.1)
        check("returned MASTER gn-01 preempts and retakes the VIP",
              st["master"] == "gn-01", str(st["nodes"]))

        print(f"\nHA PROMOTION PASS: promotion measured at {promotion_s:.2f}s "
              f"(G5 target {G5_PROMOTION_TARGET_S:.0f}s; re-verify in Phase 5)")
        return 0
    except CheckFailed as e:
        print(f"\nHA PROMOTION FAIL: {e}")
        return 1
    finally:
        if proc is not None and proc.poll() is None:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
        import shutil
        shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
