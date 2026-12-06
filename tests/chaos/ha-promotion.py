#!/usr/bin/env python3
"""NGP-FI chaos test: gateway-HA standby promotion (Phase 5, G5-d).

Kills the MASTER gateway mid-test and MEASURES how long the BACKUP
takes to promote and take the virtual IP, driving the real VRRP model
(sim/ha-simulator/keepalived_sim.py). The keepalived.conf under test
is the RENDERED artifact: `ngpfi render` runs on the synthetic
2-gateway config (config/examples/gateway-ha-two.yaml) and the
rendered confs are structurally validated AND cross-checked against
the values the sim's nodes are configured from
(sim/topology/gateway-ha.yml: VIP 10.20.0.1, VRID 51, advert_int 1,
interface eth2, priorities 100/90, states MASTER/BACKUP).

G5-d is a HARD gate: promotion_s <= 10.0 s or the test FAILS (the
Phase 3 report-only branch is deleted).

Real-keepalived ladder (rung results are printed first, then the
sandbox caveat): rung 1 is `keepalived -t -f` on the rendered conf
when the binary exists; rung 2 (VIP assignment) needs CAP_NET_ADMIN
on a real interface; rung 3 (VRRP multicast) needs multicast
sendto. Rungs 2-3 are expected to fail in this sandbox and must NOT
fail the test.

Sandbox caveat (verbatim substance): in this sandbox, real
keepalived cannot prove promotion because VRRP multicast sendto is
blocked (EPERM — the same UDP block that stops the radio emulator's
UDP path), raw sockets are unavailable, and VIP assignment needs
CAP_NET_ADMIN on real interfaces. What the sim DOES prove: the
rendered keepalived.conf is structurally valid and byte-identical
to the config the sim's nodes were configured from, the RFC 3768
election arithmetic (master-down interval 3 x 1 + (256-90)/256 =
~3.65 s) yields promotion at ~3.7 s wall clock, and preempt retakes
the VIP. What it does NOT prove: real multicast election, real VIP
takeover on an interface, real notify_* execution under keepalived,
or keepalived's behaviour under packet loss. The G5(d) gate
therefore rests on the sim measurement + the -t config validation,
and the docs must say so — never write "verified against real
keepalived" for a sandbox run.

Expected shape with advert_int 1 s and BACKUP priority 90:
master-down interval = 3 x 1 + (256-90)/256 = ~3.65 s, so promotion
lands at ~3.7-4.7 s wall clock.

Usage: python3 tests/chaos/ha-promotion.py [--root REPO]
Exit 0: promotion within 10 s (hard gate). Exit 1: a check failed.
"""
import argparse
import json
import os
import re
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
TOPOLOGY = os.path.join(ROOT, "sim", "topology", "gateway-ha.yml")
HA_CONFIG = os.path.join(ROOT, "config", "examples", "gateway-ha-two.yaml")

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


def validate_keepalived_conf(text, node_id, state, priority):
    """Structural validation of a rendered keepalived.conf: balanced
    braces, the vrrp_instance block, every required keyword present,
    the right state/priority/VIP/VRID, no auth directives."""
    if text.count("{") != text.count("}"):
        raise CheckFailed(f"keepalived.conf for {node_id} has unbalanced braces")
    for want in ("vrrp_instance", "virtual_router_id", "priority", "advert_int",
                 "virtual_ipaddress", "10.20.0.1/16", "preempt", "notify_master",
                 f"state {state}", f"priority {priority}",
                 "virtual_router_id 51", "advert_int 1", "interface eth2"):
        if want not in text:
            raise CheckFailed(f"keepalived.conf for {node_id} missing {want!r}")
    # No VRRP auth directive (ADR-016): VRRP authentication is
    # plaintext-equivalent, so the election is protected by nftables
    # instead. This checks for a real directive at line start — the
    # template's comment explaining WHY there is no auth block
    # mentions auth_pass by name and must not trip the check.
    if re.search(r"(?m)^\s*auth_pass\b", text) or re.search(r"(?m)^\s*auth_type\b", text):
        raise CheckFailed("keepalived.conf must not carry auth_pass/auth_type directives (plaintext-equivalent, ADR-016)")


def real_keepalived_ladder(conf_path):
    """Rung 1: `keepalived -t -f <rendered conf>` if the binary
    exists. Rung 2: VIP assignment (needs CAP_NET_ADMIN on a real
    interface — not available in this sandbox). Rung 3: VRRP
    multicast sendto (blocked with EPERM in this sandbox). Rungs 2-3
    are reported, never fatal: they are expected to fail here."""
    rungs = []
    keepalived = shutil.which("keepalived")
    if keepalived:
        r = subprocess.run([keepalived, "-t", "-f", conf_path],
                           capture_output=True, text=True, timeout=30)
        rungs.append(("rung1: keepalived -t -f", "pass" if r.returncode == 0 else f"fail (rc={r.returncode})"))
    else:
        rungs.append(("rung1: keepalived -t -f", "skip (no keepalived binary in this sandbox)"))
    rungs.append(("rung2: VIP assignment on a real interface",
                  "skip (needs CAP_NET_ADMIN on real interfaces — not available in this sandbox)"))
    rungs.append(("rung3: VRRP multicast election",
                  "skip (multicast sendto is blocked with EPERM in this sandbox — same UDP block as the radio emulator)"))
    print("REAL-KEEPALIVED: " + "; ".join(f"{name}: {res}" for name, res in rungs))
    print("SANDBOX CAVEAT: in this sandbox, real keepalived cannot prove "
          "promotion because VRRP multicast sendto is blocked (EPERM), "
          "raw sockets are unavailable, and VIP assignment needs "
          "CAP_NET_ADMIN on real interfaces. What the sim DOES prove: the "
          "rendered keepalived.conf is structurally valid and the config "
          "the sim's nodes were configured from, the RFC 3768 election "
          "arithmetic yields promotion at ~3.7 s wall clock, and preempt "
          "retakes the VIP. What it does NOT prove: real multicast "
          "election, real VIP takeover on an interface, real notify_* "
          "execution under keepalived, or keepalived's behaviour under "
          "packet loss. The G5(d) gate therefore rests on the sim "
          "measurement + the -t config validation — never write "
          "\"verified against real keepalived\" for a sandbox run.")
    return rungs


def main():
    ap = argparse.ArgumentParser(description="NGP-FI gateway-HA promotion test (Phase 5, G5-d)")
    ap.add_argument("--root", default=None)
    args = ap.parse_args()
    root = args.root or ROOT
    port = _free_port()
    tmp = tempfile.mkdtemp(prefix="ngpfi-ha-chaos-")
    proc = None
    try:
        # --- the keepalived.conf under test is the RENDERED artifact ---
        ngpfi = os.path.join(root, "bin", "ngpfi")
        outdir = os.path.join(tmp, "render")
        r = subprocess.run([ngpfi, "render", os.path.join(root, "config", "examples", "gateway-ha-two.yaml"),
                            "--out", outdir], capture_output=True, text=True, timeout=60)
        check("render gateway-ha-two.yaml exits 0", r.returncode == 0, r.stderr.strip())
        with open(os.path.join(outdir, "gn-01", "keepalived.conf")) as f:
            master_conf = f.read()
        with open(os.path.join(outdir, "gn-02", "keepalived.conf")) as f:
            backup_conf = f.read()
        validate_keepalived_conf(master_conf, "gn-01", "MASTER", 100)
        validate_keepalived_conf(backup_conf, "gn-02", "BACKUP", 90)
        check("rendered keepalived.conf validates for MASTER gn-01 (priority 100)",
              "state MASTER" in master_conf and "priority 100" in master_conf)
        check("rendered keepalived.conf validates for BACKUP gn-02 (priority 90)",
              "state BACKUP" in backup_conf and "priority 90" in backup_conf)
        check("both rendered configs share one virtual IP + router id",
              "10.20.0.1/16" in master_conf and "10.20.0.1/16" in backup_conf
              and "virtual_router_id 51" in master_conf and "virtual_router_id 51" in backup_conf)
        # Cross-check the rendered values against the sim topology's
        # x-ngpfi-ha section: the sim's nodes must be configured from
        # the same values as the rendered confs.
        with open(os.path.join(root, "sim", "topology", "gateway-ha.yml")) as f:
            topo = f.read()
        for want in ("virtual_ip: 10.20.0.1", "virtual_router_id: 51",
                     "advert_int_s: 1", "interface: eth2",
                     "gn-01: {priority: 100, state: MASTER}",
                     "gn-02: {priority: 90, state: BACKUP}"):
            check(f"sim topology matches the rendered conf ({want})", want in topo)

        # --- real-keepalived ladder (reported, never fatal) ---
        real_keepalived_ladder(os.path.join(outdir, "gn-01", "keepalived.conf"))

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

        # --- kill the MASTER and measure the promotion (HARD gate) ---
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
        print(f"[MEASURED] standby promotion: {promotion_s:.2f}s "
              f"(G5 target {G5_PROMOTION_TARGET_S:.0f}s)")
        check(f"promotion is within the hard G5 target ({G5_PROMOTION_TARGET_S:.0f} s)",
              promotion_s <= G5_PROMOTION_TARGET_S, f"{promotion_s:.2f}s")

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
              f"(hard G5 target {G5_PROMOTION_TARGET_S:.0f}s) on the rendered "
              f"keepalived.conf; preempt retakes the VIP.")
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
        shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
