#!/usr/bin/env python3
"""NGP-FI gateway-HA simulator (Phase 3, ADR-016).

Models the keepalived VRRP state machine (RFC 3768) for the gateway
pair in sim/topology/gateway-ha.yml, so the standby-promotion path is
exercised and MEASURED in Phase 3:
  - MASTER advertises every advert_int (1 s).
  - BACKUP waits master_down_interval = 3 * advert_int + skew, where
    skew = (256 - priority) / 256 seconds, then promotes to MASTER
    and takes the virtual IP.
  - A higher-priority node that returns preempts (preempt on).

What is real here, and what is modelled:
  - REAL: the VRRP election rules (advert interval, master-down
    interval, priority, preempt), the rendered keepalived.conf the
    sim's nodes are configured from (rendered by `ngpfi render`
    from config/examples/gateway-ha-two.yaml — the test
    cross-checks the rendered values against this topology), and
    the measured promotion time (wall clock, kill -> MASTER).
  - MODELLED: keepalived itself (not installed in this sandbox) and
    the network (adverts are in-process events, not multicast).
    Swapping in real keepalived is a config change only: the same
    keepalived.conf runs under keepalived on the gateways.
  - NOT claimed: real multicast election, real VIP takeover on an
    interface, real notify_* execution under keepalived, or
    keepalived's behaviour under packet loss. The 10 s promotion
    target is a hard G5 gate, enforced by
    tests/chaos/ha-promotion.py on the rendered conf; a measurement
    above 10 s FAILS that test.

HTTP API (all JSON):
  GET  /status                 nodes (state, priority, virtual-ip held) + events
  POST /nodes/{id}/kill        stop the node (no more adverts)
  POST /nodes/{id}/start       restart the node (preempts if higher priority)
  POST /reset                  both nodes up, MASTER re-elected

Usage:
  python3 keepalived_sim.py --topology sim/topology/gateway-ha.yml --port 8903
  python3 keepalived_sim.py --self-test
"""
import argparse
import json
import os
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))


def load_topology(path):
    import yaml
    with open(path) as f:
        doc = yaml.safe_load(f)
    ha = doc.get("x-ngpfi-ha")
    if not ha:
        raise ValueError(f"{path}: no x-ngpfi-ha section")
    return ha


class HASim:
    """Two gateways, one virtual IP, RFC 3768 election."""

    def __init__(self, ha):
        self.virtual_ip = ha["virtual_ip"]
        self.virtual_router_id = int(ha.get("virtual_router_id", 51))
        self.advert_int = float(ha.get("advert_int_s", 1))
        self.interface = ha.get("interface", "eth2")
        self.nodes = {}
        for nid, cfg in ha["nodes"].items():
            self.nodes[nid] = {
                "priority": int(cfg["priority"]),
                "state": cfg.get("state", "BACKUP"),
                "alive": True,
                "holds_vip": cfg.get("state", "BACKUP") == "MASTER",
                "last_advert": time.time(),
            }
        # RLock (not Lock): _log() and master() are both called from
        # inside locked sections — _advert_loop logs promotions /
        # preemptions while holding the lock, and status() calls
        # master() while holding it. A plain Lock deadlocks on the
        # nested acquisition (the loop thread freezes holding the lock
        # and every other thread blocks on it forever); RLock allows
        # the same thread to re-enter.
        self.lock = threading.RLock()
        self.events = []  # (ts, event, node, detail)
        self.stop = threading.Event()
        self.started_at = time.time()

    def _log(self, event, node, detail=""):
        with self.lock:
            self.events.append({"ts": time.time(), "event": event, "node": node, "detail": detail})

    def skew(self, priority):
        return (256 - priority) / 256.0

    def master_down_interval(self, priority):
        return 3 * self.advert_int + self.skew(priority)

    def master(self):
        with self.lock:
            for nid, n in self.nodes.items():
                if n["alive"] and n["state"] == "MASTER":
                    return nid
        return None

    def status(self):
        with self.lock:
            return {
                "virtual_ip": self.virtual_ip,
                "virtual_router_id": self.virtual_router_id,
                "advert_int_s": self.advert_int,
                "master": self.master(),
                "nodes": {nid: {"state": n["state"], "priority": n["priority"],
                                "alive": n["alive"], "holds_vip": n["holds_vip"]}
                          for nid, n in sorted(self.nodes.items())},
                "events": list(self.events),
            }

    def kill(self, nid):
        with self.lock:
            if nid not in self.nodes:
                return False
            self.nodes[nid]["alive"] = False
            was_master = self.nodes[nid]["state"] == "MASTER"
            self.nodes[nid]["state"] = "FAULT"
            self.nodes[nid]["holds_vip"] = False
        if was_master:
            self._log("master-down", nid, f"MASTER {nid} stopped advertising; VIP {self.virtual_ip} unheld")
        return True

    def start(self, nid):
        with self.lock:
            if nid not in self.nodes:
                return False
            self.nodes[nid]["alive"] = True
            self.nodes[nid]["state"] = "BACKUP"
            self.nodes[nid]["last_advert"] = time.time()
        self._log("node-up", nid, f"{nid} back as BACKUP (priority {self.nodes[nid]['priority']})")
        return True

    def _advert_loop(self):
        """MASTER advertises on schedule; BACKUPs watch for silence."""
        while not self.stop.is_set():
            now = time.time()
            with self.lock:
                master_id = None
                for nid, n in self.nodes.items():
                    if n["alive"] and n["state"] == "MASTER":
                        master_id = nid
                        n["last_advert"] = now
                if master_id is None:
                    # No MASTER: the highest-priority live BACKUP whose
                    # master-down interval has elapsed promotes.
                    candidates = [(n["priority"], nid) for nid, n in self.nodes.items()
                                  if n["alive"] and n["state"] == "BACKUP"]
                    if candidates:
                        candidates.sort(reverse=True)
                        prio, nid = candidates[0]
                        # Silence is measured from the last advert any
                        # MASTER sent; the sim tracks it per node.
                        last = max((n["last_advert"] for n in self.nodes.values()), default=now)
                        if now - last >= self.master_down_interval(prio):
                            self.nodes[nid]["state"] = "MASTER"
                            self.nodes[nid]["holds_vip"] = True
                            self.nodes[nid]["last_advert"] = now
                            self._log("promoted", nid,
                                      f"{nid} promoted to MASTER after {now - last:.2f}s of silence "
                                      f"(master-down interval {self.master_down_interval(prio):.2f}s); "
                                      f"VIP {self.virtual_ip} held")
                else:
                    # A live higher-priority BACKUP preempts a lower-priority MASTER.
                    for nid, n in self.nodes.items():
                        if n["alive"] and n["state"] == "BACKUP" and n["priority"] > self.nodes[master_id]["priority"]:
                            self.nodes[master_id]["state"] = "BACKUP"
                            self.nodes[master_id]["holds_vip"] = False
                            self.nodes[nid]["state"] = "MASTER"
                            self.nodes[nid]["holds_vip"] = True
                            self.nodes[nid]["last_advert"] = now
                            self._log("preempted", nid,
                                      f"{nid} (priority {n['priority']}) preempted {master_id}; "
                                      f"VIP {self.virtual_ip} held")
                            break
            time.sleep(0.05)

    def start_loop(self):
        t = threading.Thread(target=self._advert_loop, daemon=True)
        t.start()
        return t

    def stop_all(self):
        self.stop.set()


def make_handler(sim):
    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def _send(self, code, payload):
            body = json.dumps(payload).encode()
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_GET(self):
            if self.path == "/status":
                self._send(200, sim.status())
            else:
                self._send(404, {"error": "unknown path: " + self.path})

        def do_POST(self):
            parts = [p for p in self.path.split("/") if p]
            if parts == ["reset"]:
                for nid, n in sim.nodes.items():
                    n["alive"] = True
                    n["state"] = "BACKUP"
                    n["holds_vip"] = False
                # Highest priority becomes MASTER on reset.
                top = max(sim.nodes, key=lambda k: sim.nodes[k]["priority"])
                sim.nodes[top]["state"] = "MASTER"
                sim.nodes[top]["holds_vip"] = True
                sim.nodes[top]["last_advert"] = time.time()
                self._send(200, sim.status())
                return
            if len(parts) == 3 and parts[0] == "nodes" and parts[2] in ("kill", "start"):
                nid = parts[1]
                ok = sim.kill(nid) if parts[2] == "kill" else sim.start(nid)
                if not ok:
                    self._send(404, {"error": "unknown node: " + nid})
                    return
                self._send(200, sim.status())
                return
            self._send(404, {"error": "unknown path: " + self.path})

    return Handler


def self_test():
    """MASTER advertises, kill it, BACKUP promotes within the
    master-down interval, restart preempts. Fast (advert_int 0.2)."""
    ha = {
        "virtual_ip": "10.20.0.1", "virtual_router_id": 51,
        "advert_int_s": 0.2, "interface": "eth2",
        "nodes": {"gn-01": {"priority": 100, "state": "MASTER"},
                  "gn-02": {"priority": 90, "state": "BACKUP"}},
    }
    sim = HASim(ha)
    sim.start_loop()
    try:
        def wait_for(cond, timeout, desc):
            deadline = time.time() + timeout
            while time.time() < deadline:
                if cond():
                    return True
                time.sleep(0.05)
            raise AssertionError(f"self-test timed out waiting for: {desc}")

        wait_for(lambda: sim.master() == "gn-01", 5, "gn-01 MASTER at start")
        assert sim.nodes["gn-01"]["holds_vip"] is True
        assert sim.nodes["gn-02"]["holds_vip"] is False
        print("ha-sim self-test: initial MASTER gn-01 holds VIP")

        t0 = time.time()
        sim.kill("gn-01")
        wait_for(lambda: sim.master() == "gn-02", 10, "gn-02 promotes after kill")
        dt = time.time() - t0
        expect = sim.master_down_interval(90)
        assert expect - 0.2 <= dt <= expect + 1.0, \
            f"promotion took {dt:.2f}s, want ~{expect:.2f}s (master-down interval)"
        assert sim.nodes["gn-02"]["holds_vip"] is True
        print(f"ha-sim self-test: promotion OK in {dt:.2f}s (master-down interval {expect:.2f}s)")

        sim.start("gn-01")
        wait_for(lambda: sim.master() == "gn-01", 5, "gn-01 preempts on return")
        assert sim.nodes["gn-01"]["holds_vip"] is True
        assert sim.nodes["gn-02"]["holds_vip"] is False
        print("ha-sim self-test: preempt OK (gn-01 retakes VIP)")
        print("ha-sim: self-test OK")
        return 0
    finally:
        sim.stop_all()


def main():
    ap = argparse.ArgumentParser(description="NGP-FI gateway-HA simulator (Phase 3)")
    ap.add_argument("--topology", default=os.path.join(ROOT, "sim", "topology", "gateway-ha.yml"))
    ap.add_argument("--port", type=int, default=8903)
    ap.add_argument("--host", default="127.0.0.1")
    ap.add_argument("--self-test", action="store_true")
    args = ap.parse_args()
    if args.self_test:
        return self_test()
    ha = load_topology(args.topology)
    sim = HASim(ha)
    sim.start_loop()
    server = ThreadingHTTPServer((args.host, args.port), make_handler(sim))
    print(f"ngpfi ha-sim listening on http://{args.host}:{args.port} (topology: {args.topology})")
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        sim.stop_all()
    return 0


if __name__ == "__main__":
    sys.exit(main())
