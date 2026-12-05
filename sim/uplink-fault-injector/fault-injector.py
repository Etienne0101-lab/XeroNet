#!/usr/bin/env python3
"""NGP-FI uplink fault injector (spec §9).

HTTP API to bring any uplink tier up/down, degrade latency, drop packets,
or blackhole DNS — driven by chaos tests (Phase 2+). State lives in a JSON
file so the injector survives restarts. Standard library only.

Endpoints (all JSON):
  GET  /status                    all tiers + faults
  POST /tiers/{name}/down         name in depin|tvws|cellular|lora
  POST /tiers/{name}/up
  POST /tiers/{name}/degrade      {"latency_ms": N, "loss_pct": N}
  POST /tiers/{name}/blackhole-dns
  POST /reset                     all tiers up, faults cleared

Usage:
  python3 fault-injector.py [--port 8901] [--state-file FILE]
  python3 fault-injector.py --self-test
"""
import argparse
import json
import os
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

TIERS = ["depin", "tvws", "cellular", "lora"]


def fresh_state():
    return {
        "tiers": {name: {"up": True, "latency_ms": 0, "loss_pct": 0, "dns_blackholed": False}
                  for name in TIERS}
    }


class Store:
    def __init__(self, path):
        self.path = path
        if os.path.exists(path):
            with open(path) as f:
                self.state = json.load(f)
        else:
            self.state = fresh_state()
            self.save()

    def save(self):
        tmp = self.path + ".tmp"
        with open(tmp, "w") as f:
            json.dump(self.state, f, indent=2, sort_keys=True)
        os.replace(tmp, self.path)

    def set_up(self, tier, up):
        self.state["tiers"][tier]["up"] = bool(up)
        self.save()

    def degrade(self, tier, latency_ms=0, loss_pct=0):
        t = self.state["tiers"][tier]
        t["latency_ms"] = int(latency_ms)
        t["loss_pct"] = int(loss_pct)
        self.save()

    def blackhole_dns(self, tier):
        self.state["tiers"][tier]["dns_blackholed"] = True
        self.save()

    def reset(self):
        self.state = fresh_state()
        self.save()


def make_handler(store):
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

        def _read_json(self):
            length = int(self.headers.get("Content-Length") or 0)
            if not length:
                return {}
            return json.loads(self.rfile.read(length) or b"{}")

        def do_GET(self):
            if self.path == "/status":
                self._send(200, store.state)
            else:
                self._send(404, {"error": "unknown path: " + self.path})

        def do_POST(self):
            parts = [p for p in self.path.split("/") if p]
            if parts == ["reset"]:
                store.reset()
                self._send(200, store.state)
                return
            if len(parts) == 3 and parts[0] == "tiers" and parts[1] in TIERS:
                tier, action = parts[1], parts[2]
                if action == "down":
                    store.set_up(tier, False)
                elif action == "up":
                    store.set_up(tier, True)
                elif action == "degrade":
                    body = self._read_json()
                    store.degrade(tier, body.get("latency_ms", 0), body.get("loss_pct", 0))
                elif action == "blackhole-dns":
                    store.blackhole_dns(tier)
                else:
                    self._send(404, {"error": "unknown action: " + action})
                    return
                self._send(200, store.state["tiers"][tier])
                return
            self._send(404, {"error": "unknown path: " + self.path})

    return Handler


def self_test():
    """Exercise the state transitions without binding a socket."""
    import tempfile
    tmp = tempfile.mktemp(suffix=".json")
    store = Store(tmp)
    assert all(t["up"] for t in store.state["tiers"].values()), "fresh state must be all-up"
    store.set_up("depin", False)
    assert store.state["tiers"]["depin"]["up"] is False
    assert store.state["tiers"]["tvws"]["up"] is True, "tiers are independent"
    store.degrade("cellular", latency_ms=250, loss_pct=30)
    assert store.state["tiers"]["cellular"]["latency_ms"] == 250
    assert store.state["tiers"]["cellular"]["loss_pct"] == 30
    store.blackhole_dns("lora")
    assert store.state["tiers"]["lora"]["dns_blackholed"] is True
    store.reset()
    assert all(t["up"] for t in store.state["tiers"].values()), "reset must restore all-up"
    assert all(t["latency_ms"] == 0 for t in store.state["tiers"].values())
    os.unlink(tmp)
    print("fault-injector: self-test OK")
    return 0


def main():
    ap = argparse.ArgumentParser(description="NGP-FI uplink fault injector")
    ap.add_argument("--port", type=int, default=8901)
    ap.add_argument("--host", default="127.0.0.1")
    ap.add_argument("--state-file", default="fault-state.json")
    ap.add_argument("--self-test", action="store_true")
    args = ap.parse_args()
    if args.self_test:
        return self_test()
    store = Store(args.state_file)
    server = ThreadingHTTPServer((args.host, args.port), make_handler(store))
    print(f"ngpfi fault-injector listening on http://{args.host}:{args.port} (state: {args.state_file})")
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    return 0


if __name__ == "__main__":
    sys.exit(main())
