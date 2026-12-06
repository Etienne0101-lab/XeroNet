#!/usr/bin/env python3
"""NGP-FI chaos test: DTN queue + deadmesh bridge (Phase 4, Gate G4).

Drives the REAL daemon (sim prober + sim routing, 1 s probes) against
the REAL fault injector, with the REAL DTN hook script
(layers/l5-overlay/dtn/dtn-hook.sh, copied executable into the temp
dir — the repo copy is not +x).

Scenario:
  a. On P1: deadmesh inactive (no state file, nothing listening on
     the bridge port); three bundles enqueued by hand (bulk,
     background, interactive) — enqueue outside P4 is allowed.
  b. All uplinks down (DePIN + all Wi-Fi + TVWS + cellular): the
     daemon cascades to P4; dtn-enabled appears; the deadmesh bridge
     starts (state active, listening on its ephemeral port, SOCKS5
     greeting answered, and a real CONNECT through it relays an HTTP
     request to the injector); one more (interactive) bundle enqueued
     while on P4; /metrics shows depth 4 by class.
  c. Uplinks restored: the daemon recovers to P1; the queue flushes
     in priority order (interactive FIFO, then bulk, then
     background); the bridge is drained and stopped (state inactive,
     port closed); dtn-enabled is gone; /metrics shows flushed_total 4.
"""
import os
import shutil
import socket
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from chaos_lib import ChaosEnv, CheckFailed, check  # noqa: E402

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
HOOK_SRC = os.path.join(ROOT, "layers", "l5-overlay", "dtn", "dtn-hook.sh")


def enqueue(env, dest, priority, payload):
    r = env.run_cli("dtn", "enqueue", "--destination", dest,
                    "--priority", priority, "--payload", payload)
    if r.returncode != 0:
        raise CheckFailed(f"dtn enqueue failed: {r.stderr.strip()}")
    return r.stdout.strip()


def socks_connect_relay(env, target_host, target_port):
    """SOCKS5 greeting + CONNECT to target, then an HTTP request
    through the bridge. Returns the first response bytes."""
    bridge = env.deadmesh_state().get("listening")
    if not bridge:
        raise CheckFailed("deadmesh state has no listening address")
    host, port = bridge.rsplit(":", 1)
    s = socket.create_connection((host, int(port)), timeout=5)
    try:
        s.sendall(bytes([0x05, 0x01, 0x00]))
        resp = s.recv(2)
        if resp != bytes([0x05, 0x00]):
            raise CheckFailed(f"SOCKS5 greeting reply = {resp!r}, want [5 0]")
        ip = socket.inet_aton(target_host)
        req = bytes([0x05, 0x01, 0x00, 0x01]) + ip + target_port.to_bytes(2, "big")
        s.sendall(req)
        rep = s.recv(10)
        if len(rep) < 2 or rep[1] != 0x00:
            raise CheckFailed(f"SOCKS5 CONNECT reply = {rep!r}, want REP 0x00")
        s.sendall(b"GET /status HTTP/1.0\r\n\r\n")
        s.settimeout(5)
        data = b""
        while b"\r\n\r\n" not in data and len(data) < 4096:
            chunk = s.recv(4096)
            if not chunk:
                break
            data += chunk
        return data
    finally:
        s.close()


def main():
    env = ChaosEnv()
    # The real hook script, executable, in the temp dir (the repo copy
    # is not +x; the daemon execs it directly).
    hook = os.path.join(env.tmp, "dtn-hook.sh")
    shutil.copy(HOOK_SRC, hook)
    os.chmod(hook, 0o755)
    env.extra_env = {"NGPFI_DTN_HOOK": hook}
    try:
        env.start()
        env.reset()
        env.wait_active("P1", timeout=10)

        # --- (a) on P1: deadmesh inactive, enqueue three bundles ---
        check("deadmesh inactive on P1 (no state file)",
              env.deadmesh_state() == {}, str(env.deadmesh_state()))
        check("nothing listening on the deadmesh port while on P1",
              not env.tcp_connectable(f"127.0.0.1:{env.deadmesh_port}"))
        enqueue(env, "ngpfi://node-42/inbox", "bulk", "bulk-one")
        enqueue(env, "ngpfi://node-42/inbox", "background", "bg-one")
        enqueue(env, "ngpfi://node-42/inbox", "interactive", "hi")
        check("queue depth 3 after enqueue on P1", env.dtn_depth() == 3,
              str(env.dtn_queue()))
        m = env.metrics_text()
        check("/metrics reports depth by class on P1",
              'dtn_queue_depth{class="interactive"} 1' in m
              and 'dtn_queue_depth{class="bulk"} 1' in m
              and 'dtn_queue_depth{class="background"} 1' in m, m)

        # --- (b) all uplinks down -> P4, bridge up, queue grows ---
        env.tier_down("depin")
        env.wifi_down("nycmesh-1234")
        env.wifi_down("nycmesh-9876")
        env.wifi_down("linknyc")
        env.tier_down("tvws")
        env.tier_down("cellular")
        env.wait_active("P4", timeout=30)
        check("dtn-enabled marker present on P4", env.dtn_enabled())
        env.wait_for(lambda: env.deadmesh_state().get("active") is True,
                     timeout=10, desc="deadmesh state active on P4")
        st = env.deadmesh_state()
        check("deadmesh listening on its ephemeral port",
              st.get("listening") == f"127.0.0.1:{env.deadmesh_port}", str(st))
        check("deadmesh port connectable on P4",
              env.tcp_connectable(st["listening"]))
        resp = socks_connect_relay(env, "127.0.0.1", env.port)
        check("SOCKS5 CONNECT relays an HTTP request to the injector",
              b"200" in resp, repr(resp[:120]))
        enqueue(env, "ngpfi://node-42/inbox", "interactive", "hi-again")
        check("queue depth 4 on P4", env.dtn_depth() == 4,
              str(env.dtn_queue()))
        m = env.metrics_text()
        check("/metrics reports depth 4 by class on P4",
              'dtn_queue_depth{class="interactive"} 2' in m
              and 'dtn_queue_depth{class="bulk"} 1' in m
              and 'dtn_queue_depth{class="background"} 1' in m, m)

        # --- (c) uplinks restored -> P1, flush in order, bridge down ---
        env.reset()
        env.wait_active("P1", timeout=30)
        env.wait_for(lambda: env.dtn_depth() == 0,
                     timeout=15, desc="queue drains after recovery")
        check("dtn-enabled marker gone after recovery",
              not env.dtn_enabled())
        env.wait_for(lambda: env.deadmesh_state().get("active") is not True,
                     timeout=10, desc="deadmesh state inactive after recovery")
        check("deadmesh port closed after recovery (drained)",
              not env.tcp_connectable(f"127.0.0.1:{env.deadmesh_port}"))
        dels = env.deliveries()
        got = [d["id"] for d in dels]
        # Enqueue order: b-000001 bulk, b-000002 background,
        # b-000003 interactive, b-000004 interactive (on P4).
        # Flush order: interactive FIFO, then bulk, then background.
        want = ["b-000003", "b-000004", "b-000001", "b-000002"]
        check("all 4 bundles flushed in priority order",
              got == want, f"got {got}, want {want}")
        m = env.metrics_text()
        check("/metrics reports flushed_total 4 after recovery",
              "dtn_bundles_flushed_total 4" in m, m)
        check("queue empty and depth 0 after flush",
              env.dtn_depth() == 0
              and 'dtn_queue_depth{class="bulk"} 0' in m)
        print("dtn-deadmesh: PASS")
    finally:
        env.stop()


if __name__ == "__main__":
    main()
