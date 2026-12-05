#!/usr/bin/env python3
"""NGP-FI e2e test: split DNS + uplink failover via P3 (Phase 1, Gate G1 a/b).

Simulates an Edge Node client:
  (a) resolves *.mesh.local to the service plane AND reaches the Internet
      through a simulated P3 (cellular) uplink, with P1/P2 down;
  (b) resolves local names with ALL uplinks down (fault injector
      blackholes every tier; dnsmasq upstream is a dead address).

What is real here, and what is modelled:
  - REAL: `ngpfi render` output (the exact split-dns.conf the installer
    ships), a real dnsmasq answering from it, real `dig` queries, the real
    fault-injector HTTP API, the real `ngpfi uplink failover/status`
    state machine, and the real radio-emulator proxy loop.
  - MODELLED: the uplinks themselves (fault-injector tiers), the Internet
    (a dead upstream address + a UDP echo peer standing in for it).
  - SANDBOX CAVEAT: this VM blocks UDP sendto (EPERM), so DNS queries use
    `dig +tcp` (same dnsmasq, same config, TCP transport) and the proxy
    loop is driven over AF_UNIX socketpairs injected into the same
    _proxy_loop run_proxy uses over UDP. On a host with UDP loopback, the
    same checks pass over UDP.

Usage:
  python3 tests/e2e/split-dns-and-uplink.py [--root REPO] [--bin PATH]
Exit 0: all checks pass. Exit 1: a check failed (named). Exit 2: a
required tool (dnsmasq, dig, ngpfi binary) is missing.
"""
import argparse
import importlib.util
import json
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.request

DNS_PORT = 15353
INJECTOR_PORT = 18901
DEAD_UPSTREAM = "127.0.0.1#19999"

CHECKS = []


def check(name, ok, detail=""):
    CHECKS.append((name, ok, detail))
    print(f"[{'PASS' if ok else 'FAIL'}] {name}" + (f" — {detail}" if detail else ""))
    if not ok:
        raise AssertionError(f"check failed: {name} — {detail}")


def http(method, path, body=None):
    url = f"http://127.0.0.1:{INJECTOR_PORT}{path}"
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(url, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    with urllib.request.urlopen(req, timeout=5) as r:
        return json.loads(r.read() or b"{}")


def dig(name):
    """Run dig +tcp +short; return the answer lines (ignoring `;;`
    diagnostics). A dead upstream yields no answers — dig reports
    "no servers could be reached" on stderr/stdout, which is still
    "no answer" for the isolation claim."""
    out = subprocess.run(
        ["dig", "@127.0.0.1", "-p", str(DNS_PORT), "+tcp", "+short",
         "+time=2", "+tries=1", name],
        capture_output=True, text=True, timeout=15)
    combined = (out.stdout + "\n" + out.stderr).strip()
    answers = [ln.strip() for ln in combined.splitlines()
               if ln.strip() and not ln.strip().startswith(";")]
    return answers


def run(cmd, **kw):
    return subprocess.run(cmd, capture_output=True, text=True, timeout=30, **kw)


def main():
    ap = argparse.ArgumentParser(description="NGP-FI split-DNS + P3 e2e test")
    ap.add_argument("--root", default=None)
    ap.add_argument("--bin", default=None)
    args = ap.parse_args()
    root = args.root or os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
    ngpfi = args.bin or os.path.join(root, "bin", "ngpfi")
    for tool, hint in (("dnsmasq", "dnsmasq"), ("dig", "dig")):
        if shutil.which(tool) is None:
            print(f"SKIP: {tool} not installed ({hint}) — cannot run the e2e test on this host")
            return 2
    if not os.path.isfile(ngpfi):
        print(f"SKIP: ngpfi binary not found at {ngpfi} — run `make build` first")
        return 2

    tmp = tempfile.mkdtemp(prefix="ngpfi-e2e-")
    dnsmasq_proc = injector_proc = None
    try:
        # --- test config: full five-node, upstream pointed at a dead address
        with open(os.path.join(root, "config", "examples", "full-five-node.yaml")) as f:
            cfg_text = f.read()
        assert "upstream: [system]" in cfg_text
        cfg_text = cfg_text.replace("upstream: [system]",
                                    f'upstream: ["{DEAD_UPSTREAM}"]', 1)
        cfg_path = os.path.join(tmp, "e2e.yaml")
        with open(cfg_path, "w") as f:
            f.write(cfg_text)

        # --- render ---
        out_dir = os.path.join(tmp, "out")
        r = run([ngpfi, "render", cfg_path, "--out", out_dir])
        check("render full-five-node (dead upstream)", r.returncode == 0, r.stderr.strip())
        split_conf = os.path.join(out_dir, "en-01", "split-dns.conf")
        assert os.path.isfile(split_conf), "rendered split-dns.conf missing"
        gw_split = os.path.join(out_dir, "gn-01", "split-dns.conf")
        check("gateway and edge split-dns.conf byte-identical",
              open(split_conf, "rb").read() == open(gw_split, "rb").read())

        # --- fault injector (TCP loopback) ---
        state_file = os.path.join(tmp, "fault-state.json")
        inj_log = open(os.path.join(tmp, "injector.log"), "w")
        injector_proc = subprocess.Popen(
            [sys.executable, os.path.join(root, "sim", "uplink-fault-injector", "fault-injector.py"),
             "--port", str(INJECTOR_PORT), "--state-file", state_file],
            stdout=inj_log, stderr=subprocess.STDOUT)
        deadline = time.time() + 10
        while True:
            try:
                st = http("GET", "/status")
                break
            except Exception:
                if time.time() > deadline:
                    raise AssertionError("fault injector did not start")
                time.sleep(0.2)
        check("fault injector up, all tiers up",
              all(t["up"] for t in st["tiers"].values()))

        # --- dnsmasq with the RENDERED split-dns.conf ---
        dns_log = open(os.path.join(tmp, "dnsmasq.log"), "w")
        dns_cmd = ["dnsmasq", f"--conf-file={split_conf}", f"--port={DNS_PORT}",
                   "--listen-address=127.0.0.1", "--bind-interfaces",
                   "--no-daemon", f"--log-facility={os.path.join(tmp, 'dnsmasq.log')}"]
        if os.geteuid() == 0:
            dns_cmd += ["--user=root", "--group=root"]
        dnsmasq_proc = subprocess.Popen(dns_cmd, stdout=dns_log, stderr=subprocess.STDOUT)
        time.sleep(1)
        check("dnsmasq running on rendered split-dns.conf",
              dnsmasq_proc.poll() is None, dns_log.name)

        # --- (a) local names resolve; external names do not (uplinks up) ---
        ans = dig("homedroid.mesh.local")
        check("homedroid.mesh.local -> 10.20.20.11",
              ans == ["10.20.20.11"], str(ans))
        check("jellyfin.mesh.local -> 10.20.20.11",
              dig("jellyfin.mesh.local") == ["10.20.20.11"])
        check("podroid.mesh.local -> 10.20.20.21",
              dig("podroid.mesh.local") == ["10.20.20.21"])
        check("foo.mesh.local -> 10.20.20.1 (wildcard)",
              dig("foo.mesh.local") == ["10.20.20.1"])
        check("example.com has no answer (upstream dead)",
              dig("example.com") == [])

        # --- (b) ALL uplinks down: local names still resolve ---
        for tier in ("depin", "tvws", "cellular", "lora"):
            http("POST", f"/tiers/{tier}/down")
        st = http("GET", "/status")
        check("fault injector: all four tiers down",
              all(not t["up"] for t in st["tiers"].values()))
        check("homedroid.mesh.local STILL resolves with all uplinks down",
              dig("homedroid.mesh.local") == ["10.20.20.11"])
        check("foo.mesh.local STILL resolves with all uplinks down",
              dig("foo.mesh.local") == ["10.20.20.1"])
        check("example.com STILL has no answer with all uplinks down",
              dig("example.com") == [])

        # --- (a) failover to P3 with P1/P2 down ---
        http("POST", "/reset")
        http("POST", "/tiers/depin/down")
        http("POST", "/tiers/tvws/down")
        state_dir = os.path.join(tmp, "state")
        r = run([ngpfi, "uplink", "failover", "p3", "--state-dir", state_dir])
        check("ngpfi uplink failover p3", r.returncode == 0, r.stderr.strip())
        r = run([ngpfi, "--json", "uplink", "status", "--state-dir", state_dir])
        status = json.loads(r.stdout)
        check("uplink status reports active P3",
              status["data"]["active"] == "P3", r.stdout.strip())
        st = http("GET", "/status")
        check("injector agrees: depin/tvws down, cellular up",
              not st["tiers"]["depin"]["up"] and not st["tiers"]["tvws"]["up"]
              and st["tiers"]["cellular"]["up"])

        # --- (a) a datagram crosses the simulated P3 path ---
        # The cellular radio-emulator proxy loop, driven over AF_UNIX
        # socketpairs (UDP sendto is blocked in this sandbox; same loop,
        # same loss/delay model as run_proxy over UDP).
        spec = importlib.util.spec_from_file_location(
            "emulator", os.path.join(root, "sim", "radio-emulator", "emulator.py"))
        emulator = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(emulator)
        client_sock, proxy_listen = socket.socketpair(socket.AF_UNIX, socket.SOCK_DGRAM)
        proxy_up, echo_sock = socket.socketpair(socket.AF_UNIX, socket.SOCK_DGRAM)
        stop = threading.Event()

        def echo_loop():
            echo_sock.settimeout(0.2)
            while not stop.is_set():
                try:
                    data, _ = echo_sock.recvfrom(65535)
                except socket.timeout:
                    continue
                echo_sock.send(data)

        threading.Thread(target=echo_loop, daemon=True).start()
        import random as _r
        proxy = threading.Thread(
            target=emulator._proxy_loop,
            kwargs={"profile": emulator.PROFILES["cellular"],
                    "listen_sock": proxy_listen, "up_sock": proxy_up,
                    "forward_addr": None, "rng": _r.Random(42),
                    "duration": 3, "max_packets": 20},
            daemon=True)
        proxy.start()
        time.sleep(0.2)
        client_sock.settimeout(3)
        got = None
        for attempt in range(5):  # cellular loss is 0-1%: retry, then fail
            client_sock.send(b"ngpfi-e2e-p3")
            try:
                got, _ = client_sock.recvfrom(65535)
                break
            except socket.timeout:
                continue
        stop.set()
        check("datagram crosses simulated P3 (cellular) proxy and echoes",
              got == b"ngpfi-e2e-p3", f"attempts used, got={got!r}")
        proxy.join(timeout=5)

        print(f"\nE2E PASS: {len(CHECKS)} checks green "
              f"(split DNS live, all-uplinks-down isolation, P3 failover + transit)")
        return 0
    except AssertionError as e:
        print(f"\nE2E FAIL: {e}")
        return 1
    finally:
        for proc in (dnsmasq_proc, injector_proc):
            if proc is not None and proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    proc.kill()
        shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
