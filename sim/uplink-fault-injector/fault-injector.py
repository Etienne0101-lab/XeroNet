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

  GET  /wifi                      emulated NYC free Wi-Fi networks (Phase 2)
  POST /wifi/{id}/down            take a Wi-Fi network down (injectable outage)
  POST /wifi/{id}/up
  POST /wifi/{id}/degrade         {"latency_ms": N, "loss_pct": N, "bandwidth_kbps": N}
  POST /wifi/{id}/portal          {"state": "present"|"cleared"|"none"}
  POST /wifi/{id}/attach          mark the network attached (optimizer selection)
  POST /wifi/{id}/detach

Wi-Fi networks (Phase 2, ADR-012): three emulated NYC networks. The
portal on LinkNYC starts "present": the optimizer must NOT route
traffic through it until the operator clears it (portal-clear), which
the chaos tests assert. IDs are stable slugs; SSIDs are display names.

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

# Emulated NYC free Wi-Fi networks (Phase 2, ADR-012). Scores with the
# Phase 2 optimizer weights: nycmesh-1234 ~78 (wins P1 from healthy
# DePIN, ref 70), nycmesh-9876 ~55 (eligible backup), LinkNYC would
# score ~85 but its portal starts "present", so it is ineligible until
# the operator clears it.
WIFI_NETWORKS = [
    {"id": "nycmesh-1234", "ssid": "NYC Mesh \u2014 node-1234", "kind": "nycmesh",
     "signal_dbm": -55, "latency_ms": 25, "loss_pct": 1, "bandwidth_kbps": 25000,
     "portal": "none", "up": True, "attached": False},
    {"id": "linknyc", "ssid": "LinkNYC", "kind": "linknyc",
     "signal_dbm": -50, "latency_ms": 20, "loss_pct": 0, "bandwidth_kbps": 50000,
     "portal": "present", "up": True, "attached": False},
    {"id": "nycmesh-9876", "ssid": "NYC Mesh \u2014 node-9876", "kind": "nycmesh",
     "signal_dbm": -72, "latency_ms": 60, "loss_pct": 3, "bandwidth_kbps": 8000,
     "portal": "none", "up": True, "attached": False},
]


def fresh_wifi():
    return {"networks": [dict(n) for n in WIFI_NETWORKS]}


def fresh_state():
    return {
        "tiers": {name: {"up": True, "latency_ms": 0, "loss_pct": 0, "dns_blackholed": False}
                  for name in TIERS},
        "wifi": fresh_wifi(),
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

    # --- Wi-Fi networks (Phase 2) ---

    def wifi_network(self, nid):
        for n in self.state["wifi"]["networks"]:
            if n["id"] == nid:
                return n
        return None

    def wifi_set_up(self, nid, up):
        n = self.wifi_network(nid)
        if n is None:
            return False
        n["up"] = bool(up)
        self.save()
        return True

    def wifi_degrade(self, nid, latency_ms=None, loss_pct=None, bandwidth_kbps=None):
        n = self.wifi_network(nid)
        if n is None:
            return False
        if latency_ms is not None:
            n["latency_ms"] = int(latency_ms)
        if loss_pct is not None:
            n["loss_pct"] = int(loss_pct)
        if bandwidth_kbps is not None:
            n["bandwidth_kbps"] = int(bandwidth_kbps)
        self.save()
        return True

    def wifi_set_portal(self, nid, state):
        n = self.wifi_network(nid)
        if n is None or state not in ("present", "cleared", "none"):
            return False
        n["portal"] = state
        self.save()
        return True

    def wifi_attach(self, nid, attached):
        n = self.wifi_network(nid)
        if n is None:
            return False
        for other in self.state["wifi"]["networks"]:
            other["attached"] = False
        n["attached"] = bool(attached)
        self.save()
        return True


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
            elif self.path == "/wifi":
                self._send(200, store.state["wifi"])
            else:
                self._send(404, {"error": "unknown path: " + self.path})

        def do_POST(self):
            parts = [p for p in self.path.split("/") if p]
            if parts == ["reset"]:
                store.reset()
                self._send(200, store.state)
                return
            if len(parts) == 3 and parts[0] == "wifi":
                nid, action = parts[1], parts[2]
                if store.wifi_network(nid) is None:
                    self._send(404, {"error": "unknown Wi-Fi network: " + nid})
                    return
                if action == "down":
                    store.wifi_set_up(nid, False)
                elif action == "up":
                    store.wifi_set_up(nid, True)
                elif action == "degrade":
                    body = self._read_json()
                    store.wifi_degrade(nid, body.get("latency_ms"), body.get("loss_pct"),
                                       body.get("bandwidth_kbps"))
                elif action == "portal":
                    body = self._read_json()
                    if not store.wifi_set_portal(nid, body.get("state", "")):
                        self._send(400, {"error": "portal state must be present|cleared|none"})
                        return
                elif action == "attach":
                    store.wifi_attach(nid, True)
                elif action == "detach":
                    store.wifi_attach(nid, False)
                else:
                    self._send(404, {"error": "unknown action: " + action})
                    return
                self._send(200, store.wifi_network(nid))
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
    # Wi-Fi networks (Phase 2): three emulated NYC networks, LinkNYC
    # portal present by default; attach is exclusive; portal clears.
    wifi = store.state["wifi"]["networks"]
    assert [n["id"] for n in wifi] == ["nycmesh-1234", "linknyc", "nycmesh-9876"]
    assert store.wifi_network("linknyc")["portal"] == "present"
    assert store.wifi_network("bogus") is None
    store.wifi_set_up("nycmesh-1234", False)
    assert store.wifi_network("nycmesh-1234")["up"] is False
    store.wifi_degrade("nycmesh-9876", latency_ms=400, loss_pct=30, bandwidth_kbps=500)
    n = store.wifi_network("nycmesh-9876")
    assert (n["latency_ms"], n["loss_pct"], n["bandwidth_kbps"]) == (400, 30, 500)
    assert store.wifi_set_portal("linknyc", "bogus") is False
    assert store.wifi_set_portal("linknyc", "cleared") is True
    assert store.wifi_network("linknyc")["portal"] == "cleared"
    store.wifi_attach("nycmesh-1234", True)
    assert store.wifi_network("nycmesh-1234")["attached"] is True
    store.wifi_attach("nycmesh-9876", True)
    assert store.wifi_network("nycmesh-9876")["attached"] is True
    assert store.wifi_network("nycmesh-1234")["attached"] is False, "attach is exclusive"
    store.reset()
    assert all(t["up"] for t in store.state["tiers"].values()), "reset must restore all-up"
    assert all(t["latency_ms"] == 0 for t in store.state["tiers"].values())
    assert store.wifi_network("linknyc")["portal"] == "present", "reset must restore the LinkNYC portal"
    assert store.wifi_network("nycmesh-1234")["up"] is True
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
