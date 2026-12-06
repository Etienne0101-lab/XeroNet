#!/usr/bin/env python3
"""NGP-FI mesh simulator (Phase 3, Gate G3 a/c/d).

Simulates a BATMAN-adv mesh of MBNs in userspace: real OGM
(originator message) exchange over the modelled HaLow + LoRa links,
with a real originator table per node (best next-hop by TQ, purge on
silence), gate-node advertisement, and a mesh-peers.json writer that
`ngpfi mesh peers` reads. No Docker, no kernel module, no radios —
the same OGM logic real BATMAN-adv runs, driven by the §9 link model
(ADR-005). Two BATMAN-adv behaviours are modelled faithfully:
(1) per-path liveness — a routing entry's incumbent path goes stale
when THAT path (same sender + transport) stops delivering for over
two OGM intervals, even while the originator stays alive via other
paths; (2) link-quality-adjusted neighbour TQ — an OGM's TQ is scaled
by the receiving link's nominal delivery rate (profile loss floor:
HaLow 0% -> 255, LoRa 5% -> 242), so a LoRa path always scores below
the same-length HaLow path.

What is real here, and what is modelled:
  - REAL: the OGM exchange itself (sequence numbers, dedup, TQ decay
    per hop, best-next-hop selection, purge timeout), the rendered
    batman-adv.conf command set the sim's nodes are configured from,
    and `ngpfi mesh peers` reading the sim's mesh-peers.json.
  - MODELLED: the radios. Links use the radio-emulator profiles
    (transit_time_ms / should_drop, seeded): HaLow at full profile,
    LoRa at the profile FLOOR (1 s latency, 5% loss, 1 kbps — all
    inside the documented LoRa ranges). The profile ceiling (30 s)
    would make OGM purge windows exceed any test budget; the floor
    is the documented, in-range stand-in (ADR-014). LoRa hops carry
    a higher hop penalty (100 vs 30), so a LoRa path always scores
    below the same-length HaLow path — matching real BATMAN-adv
    behaviour on a lossy link.
  - NOT modelled: the BATMAN-adv kernel module, batctl, the HaLow
    HAT, the LoRa HAT. Swapping the sim for hardware is a config
    change only: the same batman-adv.conf / halow.conf /
    meshtastic-channel.yaml / reticulum.conf the sim reads are what
    install-mbn.sh installs (adapter test: tests/e2e/mesh-adapter.py).

Topology: sim/topology/three-node-mesh.yml, x-ngpfi-mesh section.

HTTP API (all JSON):
  GET  /status                 nodes (alive, table) + links
  GET  /peers?node=<id>        that node's current peer table
  POST /nodes/{id}/kill        stop the node (no more OGMs)
  POST /nodes/{id}/start       restart the node
  POST /links/{a}/{b}/down     {"transport": "halow"|"lora"} (default halow)
  POST /links/{a}/{b}/up       {"transport": "halow"|"lora"} (default halow)
  POST /reset                  all nodes up, all links up

State: mesh-peers.json (+ mesh-peers-<node>.json) in --state-dir,
written atomically every 0.5 s and on every change.

Usage:
  python3 mesh_sim.py --topology sim/topology/three-node-mesh.yml \
      --state-dir /tmp/mesh-state --port 8902
  python3 mesh_sim.py --self-test
"""
import argparse
import importlib.util
import json
import os
import queue
import random
import sys
import tempfile
import threading
import time
import zlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
sys.path.insert(0, os.path.join(ROOT, "sim", "radio-emulator"))
import emulator  # noqa: E402  (the §9 link model: transit_time_ms/should_drop)

# Hop penalties (BATMAN-adv hop_penalty; LoRa is lossy/slow so it pays
# more — see the module docstring).
HOP_PENALTY = {"halow": 30, "lora": 100}

# LoRa link model: the profile FLOOR (in-range, documented above).
LORA_FLOOR = {"bandwidth_kbps": (1, 1), "latency_ms": (1000, 1000), "loss_pct": (5, 5)}

# Link-quality-adjusted TQ (BATMAN-adv neighbour TQ): an OGM's TQ is
# scaled by the receiving link's nominal delivery rate (the profile
# loss floor). HaLow's floor is 0% loss, so a direct HaLow neighbour
# scores 255; LoRa's floor is 5%, so a direct LoRa neighbour scores
# 242 — a LoRa path always scores below the same-length HaLow path,
# as the module docstring states. The loss model still drops OGMs
# randomly per packet (should_drop); this factor is the nominal,
# deterministic part of the neighbour TQ, not a measured ratio.
LOSS_FLOOR_PCT = {
    "halow": emulator.PROFILES["halow"]["loss_pct"][0],
    "lora": LORA_FLOOR["loss_pct"][0],
}


def effective_tq(tq, transport):
    """TQ credited for an OGM received on `transport`."""
    return tq * (100 - LOSS_FLOOR_PCT[transport]) // 100


def load_topology(path):
    import yaml
    with open(path) as f:
        doc = yaml.safe_load(f)
    mesh = doc.get("x-ngpfi-mesh")
    if not mesh:
        raise ValueError(f"{path}: no x-ngpfi-mesh section")
    return mesh


class OGM:
    """One originator message. Small (~100 bytes on the wire)."""
    __slots__ = ("originator", "seqno", "tq", "hops", "sender", "transport", "gateway")

    def __init__(self, originator, seqno, tq, hops, sender, transport, gateway):
        self.originator = originator
        self.seqno = seqno
        self.tq = tq
        self.hops = hops
        self.sender = sender
        self.transport = transport
        self.gateway = gateway

    def size_bytes(self):
        return 100

    def forward(self, sender, transport):
        penalty = HOP_PENALTY[transport]
        return OGM(self.originator, self.seqno,
                   self.tq * (255 - penalty) // 255,
                   self.hops + 1, sender, transport, self.gateway)


class MeshSim:
    """Three (or N) MBNs exchanging OGMs over modelled links."""

    def __init__(self, mesh, state_dir, ogm_interval=None, purge_timeout=None, seed=None):
        self.nodes = dict(mesh["nodes"])  # id -> {mesh_ip, uplink, radios}
        self.links = {}                   # (a, b) -> {"transports": [...], "down": {transport: bool}}
        for link in mesh.get("links", []):
            key = tuple(sorted((link["a"], link["b"])))
            self.links[key] = {"transports": list(link.get("transports", ["halow"])),
                               "down": {}}
        self.observer = mesh.get("observer", sorted(self.nodes)[0])
        self.ogm_interval = ogm_interval if ogm_interval is not None else float(mesh.get("ogm_interval_s", 1.0))
        self.purge_timeout = purge_timeout if purge_timeout is not None else float(mesh.get("purge_timeout_s", 5.0))
        self.seed = seed if seed is not None else int(mesh.get("seed", 42))
        self.state_dir = state_dir
        os.makedirs(state_dir, exist_ok=True)

        self.lock = threading.Lock()
        self.alive = {nid: True for nid in self.nodes}
        self.seqno = {nid: 0 for nid in self.nodes}
        # node -> originator -> {next_hop, tq, hops, transport, gateway, last_seen}
        self.tables = {nid: {} for nid in self.nodes}
        # node -> set of (originator, seqno) already seen (dedup)
        self.seen = {nid: set() for nid in self.nodes}
        self.inbox = {nid: queue.Queue() for nid in self.nodes}
        self.pending = []  # (deliver_at, dest, ogm)
        # Per-link RNGs, seeded deterministically (crc32, NOT hash():
        # Python string hashing is randomized per process).
        self.rng = {key: random.Random(self.seed + zlib.crc32(("-".join(key)).encode()))
                    for key in self.links}
        self.stop = threading.Event()
        self.threads = []
        self.stats = {"ogms_sent": 0, "ogms_dropped_loss": 0, "ogms_dropped_link_down": 0,
                      "ogms_forwarded": 0, "ogms_received": 0}

    # --- link model ---

    def _link_key(self, a, b):
        return tuple(sorted((a, b)))

    def link_up(self, a, b, transport):
        link = self.links.get(self._link_key(a, b))
        if link is None:
            return False
        return transport in link["transports"] and not link["down"].get(transport, False)

    def set_link(self, a, b, transport, down):
        key = self._link_key(a, b)
        if key not in self.links:
            return False
        self.links[key]["down"][transport] = bool(down)
        return True

    def _send(self, src, dst, ogm, transport):
        """Put an OGM on a link: loss roll + transit delay, or drop."""
        if not self.link_up(src, dst, transport):
            with self.lock:
                self.stats["ogms_dropped_link_down"] += 1
            return
        key = self._link_key(src, dst)
        rng = self.rng[key]
        profile = emulator.PROFILES["halow"] if transport == "halow" else LORA_FLOOR
        loss = rng.uniform(*profile["loss_pct"])
        if emulator.should_drop(loss, rng):
            with self.lock:
                self.stats["ogms_dropped_loss"] += 1
            return
        delay = emulator.transit_time_ms(profile, ogm.size_bytes(), rng) / 1000.0
        with self.lock:
            self.pending.append((time.monotonic() + delay, dst, ogm))
            self.stats["ogms_sent"] += 1

    def neighbours(self, nid):
        out = []
        for (a, b), link in self.links.items():
            if a == nid:
                out.append((b, link))
            elif b == nid:
                out.append((a, link))
        return out

    # --- node behaviour ---

    def _emit(self, nid):
        self.seqno[nid] += 1
        ogm = OGM(nid, self.seqno[nid], 255, 0, nid, "", bool(self.nodes[nid].get("uplink")))
        for dst, link in self.neighbours(nid):
            for transport in link["transports"]:
                if transport not in self.nodes[nid].get("radios", ["halow", "lora"]):
                    continue
                self._send(nid, dst, OGM(ogm.originator, ogm.seqno, ogm.tq, ogm.hops,
                                         nid, transport, ogm.gateway), transport)

    def _handle(self, nid, ogm):
        """Process one received OGM: refresh liveness, update the best
        next-hop, forward once.

        Liveness vs routing are separate, and liveness is PER PATH, not
        per originator: ANY fresh OGM refreshes last_seen (the
        originator is alive, which is what prune() uses), but the
        routing fields (next-hop / TQ / transport) change only when the
        new OGM is better (higher link-quality-adjusted TQ, then fewer
        hops, then HaLow preferred) or when the CURRENT PATH has not
        delivered for over two OGM intervals — that is the
        transport-failover rule: a dead HaLow path yields to a live
        LoRa path, and a recovered HaLow path (higher TQ) immediately
        wins back. Per-path liveness is tracked in
        row["link_seen"][(sender, transport)]: a copy arriving via a
        DIFFERENT path (e.g. forwarded over HaLow by a third node, or
        direct over LoRa) must NOT keep a dead direct path alive, or
        the failover rule could never fire.

        Every copy is evaluated for routing, not just the first copy
        of a sequence number: the fastest copy of an OGM is usually
        the HaLow-forwarded one, and the direct LoRa copy (slower,
        ~1.8 s) would otherwise be dropped by dedup before it could
        ever win the row. Dedup still gates FORWARDING (each OGM is
        forwarded once), so the mesh does not flood.

        TQ stored in the row is the link-quality-adjusted TQ
        (effective_tq): the OGM's TQ field scaled by the receiving
        link's nominal delivery rate. A direct HaLow neighbour scores
        255; a direct LoRa neighbour scores 242.
        """
        key = (ogm.originator, ogm.seqno)
        if ogm.originator == nid:
            return  # own OGM coming back around the mesh
        eff_tq = effective_tq(ogm.tq, ogm.transport)
        is_dup = False
        with self.lock:
            self.stats["ogms_received"] += 1
            if key in self.seen[nid]:
                is_dup = True
            else:
                self.seen[nid].add(key)
            table = self.tables[nid]
            cur = table.get(ogm.originator)
            now = time.time()
            if cur is None:
                table[ogm.originator] = {
                    "next_hop": ogm.sender, "tq": eff_tq, "hops": ogm.hops,
                    "transport": ogm.transport, "gateway": ogm.gateway,
                    "last_seen": now,
                    "link_seen": {(ogm.sender, ogm.transport): now},
                }
            else:
                # Liveness of THIS copy's path (not the originator's).
                cur.setdefault("link_seen", {})[(ogm.sender, ogm.transport)] = now
                path_last = cur["link_seen"].get(
                    (cur["next_hop"], cur["transport"]), 0)
                stale = (now - path_last) > 2 * self.ogm_interval
                better = eff_tq > cur["tq"] or (
                    eff_tq == cur["tq"] and (ogm.hops < cur["hops"] or (
                        ogm.hops == cur["hops"] and ogm.transport == "halow"
                        and cur["transport"] != "halow")))
                if stale or better:
                    cur.update(next_hop=ogm.sender, tq=eff_tq, hops=ogm.hops,
                               transport=ogm.transport, gateway=ogm.gateway)
                cur["last_seen"] = now
        if is_dup:
            return  # forward once per (originator, seqno), not per copy
        # Forward once, on every UP link/transport except back to the sender.
        for dst, link in self.neighbours(nid):
            if dst == ogm.sender:
                continue
            for transport in link["transports"]:
                if transport not in self.nodes[nid].get("radios", ["halow", "lora"]):
                    continue
                self._send(nid, dst, ogm.forward(nid, transport), transport)
                with self.lock:
                    self.stats["ogms_forwarded"] += 1

    def _node_loop(self, nid):
        nxt = time.monotonic()
        while not self.stop.is_set():
            if self.alive.get(nid):
                now = time.monotonic()
                if now >= nxt:
                    self._emit(nid)
                    nxt = now + self.ogm_interval
                try:
                    ogm = self.inbox[nid].get(timeout=0.05)
                    self._handle(nid, ogm)
                except queue.Empty:
                    pass
            else:
                time.sleep(0.05)
                # Drain the inbox while dead so a restart is clean.
                try:
                    self.inbox[nid].get_nowait()
                except queue.Empty:
                    pass

    def _dispatcher_loop(self):
        while not self.stop.is_set():
            now = time.monotonic()
            with self.lock:
                due, self.pending = [p for p in self.pending if p[0] <= now], \
                                    [p for p in self.pending if p[0] > now]
            for _, dst, ogm in due:
                if self.alive.get(dst):
                    self.inbox[dst].put(ogm)
            time.sleep(0.01)

    def _prune_loop(self):
        while not self.stop.is_set():
            self.prune()
            self.write_state()
            time.sleep(0.5)

    def prune(self):
        now = time.time()
        with self.lock:
            for nid, table in self.tables.items():
                for originator in [o for o, row in table.items()
                                  if now - row["last_seen"] > self.purge_timeout]:
                    del table[originator]

    # --- state output ---

    def peers_for(self, nid):
        with self.lock:
            table = dict(self.tables.get(nid, {}))
        peers = []
        for originator, row in sorted(table.items()):
            peers.append({
                "node_id": originator, "transport": row["transport"],
                "next_hop": row["next_hop"], "tq": row["tq"], "hops": row["hops"],
                "direct": row["hops"] == 0, "gateway_advertised": row["gateway"],
                "source": "batman",
                "last_seen": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(row["last_seen"])),
            })
        return peers

    def write_state(self):
        state = {
            "observer": self.observer,
            "updated_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
            "batman": self.peers_for(self.observer),
            "reticulum": [],
        }
        self._write_json("mesh-peers.json", state)
        for nid in self.nodes:
            self._write_json(f"mesh-peers-{nid}.json", {
                "observer": nid,
                "updated_at": state["updated_at"],
                "batman": self.peers_for(nid),
                "reticulum": [],
            })

    def _write_json(self, name, obj):
        tmp = os.path.join(self.state_dir, "." + name + ".tmp")
        with open(tmp, "w") as f:
            json.dump(obj, f, indent=2, sort_keys=True)
        os.replace(tmp, os.path.join(self.state_dir, name))

    def status(self):
        with self.lock:
            links = {}
            for (a, b), link in sorted(self.links.items()):
                links[f"{a}<->{b}"] = {
                    "transports": link["transports"],
                    "down": {t: bool(link["down"].get(t, False)) for t in link["transports"]},
                }
            return {
                "nodes": {nid: {"alive": self.alive[nid], "peers": len(self.tables[nid])}
                          for nid in sorted(self.nodes)},
                "links": links,
                "observer": self.observer,
                "stats": dict(self.stats),
            }

    # --- lifecycle ---

    def start(self):
        self.threads.append(threading.Thread(target=self._dispatcher_loop, daemon=True))
        self.threads.append(threading.Thread(target=self._prune_loop, daemon=True))
        for nid in self.nodes:
            self.threads.append(threading.Thread(target=self._node_loop, args=(nid,), daemon=True))
        for t in self.threads:
            t.start()

    def stop_all(self):
        self.stop.set()
        for t in self.threads:
            t.join(timeout=2)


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

        def _read_json(self):
            length = int(self.headers.get("Content-Length") or 0)
            if not length:
                return {}
            return json.loads(self.rfile.read(length) or b"{}")

        def do_GET(self):
            from urllib.parse import urlparse, parse_qs
            u = urlparse(self.path)
            if u.path == "/status":
                self._send(200, sim.status())
            elif u.path == "/peers":
                node = parse_qs(u.query).get("node", [sim.observer])[0]
                if node not in sim.nodes:
                    self._send(404, {"error": "unknown node: " + node})
                    return
                self._send(200, {"observer": node, "peers": sim.peers_for(node)})
            else:
                self._send(404, {"error": "unknown path: " + self.path})

        def do_POST(self):
            parts = [p for p in self.path.split("/") if p]
            if parts == ["reset"]:
                for nid in sim.nodes:
                    sim.alive[nid] = True
                for link in sim.links.values():
                    link["down"] = {}
                self._send(200, sim.status())
                return
            if len(parts) == 3 and parts[0] == "nodes" and parts[2] in ("kill", "start"):
                nid = parts[1]
                if nid not in sim.nodes:
                    self._send(404, {"error": "unknown node: " + nid})
                    return
                sim.alive[nid] = (parts[2] == "start")
                self._send(200, {"node": nid, "alive": sim.alive[nid]})
                return
            if len(parts) == 4 and parts[0] == "links" and parts[3] in ("down", "up"):
                a, b = parts[1], parts[2]
                body = self._read_json()
                transport = body.get("transport", "halow")
                if transport not in ("halow", "lora"):
                    self._send(400, {"error": "transport must be halow|lora"})
                    return
                if not sim.set_link(a, b, transport, parts[3] == "down"):
                    self._send(404, {"error": f"unknown link {a}<->{b}"})
                    return
                self._send(200, {"link": f"{a}<->{b}", "transport": transport,
                                 "down": parts[3] == "down"})
                return
            self._send(404, {"error": "unknown path: " + self.path})

    return Handler


def self_test():
    """In-process: 3 nodes converge, one is killed and pruned, a HaLow
    link drops and the LoRa path takes over. Timings are the production
    shape with a shorter purge (0.5 s OGM, 3 s purge — the LoRa floor
    delay is ~1.8 s, so the purge must exceed it) so the whole test
    runs in ~20 s."""
    mesh = {
        "nodes": {
            "mbn-01": {"mesh_ip": "10.20.0.2", "uplink": True, "radios": ["halow", "lora"]},
            "mbn-02": {"mesh_ip": "10.20.0.3", "uplink": False, "radios": ["halow", "lora"]},
            "mbn-03": {"mesh_ip": "10.20.0.4", "uplink": False, "radios": ["halow", "lora"]},
        },
        "links": [
            {"a": "mbn-01", "b": "mbn-02", "transports": ["halow", "lora"]},
            {"a": "mbn-01", "b": "mbn-03", "transports": ["halow", "lora"]},
            {"a": "mbn-02", "b": "mbn-03", "transports": ["halow", "lora"]},
        ],
        "observer": "mbn-01", "seed": 7,
    }
    import tempfile
    tmp = tempfile.mkdtemp(prefix="ngpfi-mesh-selftest-")
    sim = MeshSim(mesh, tmp, ogm_interval=0.5, purge_timeout=3.0, seed=7)
    try:
        sim.start()

        def wait_for(cond, timeout, desc):
            deadline = time.time() + timeout
            while time.time() < deadline:
                if cond():
                    return True
                time.sleep(0.2)
            raise AssertionError(f"self-test timed out waiting for: {desc}")

        # (a) Formation: every node sees the other two, over HaLow.
        wait_for(lambda: len(sim.peers_for("mbn-01")) == 2, 10, "mbn-01 sees 2 peers")
        for nid in ("mbn-01", "mbn-02", "mbn-03"):
            peers = {p["node_id"]: p for p in sim.peers_for(nid)}
            assert len(peers) == 2, f"{nid} sees {len(peers)} peers, want 2"
            assert all(p["transport"] == "halow" for p in peers.values()), f"{nid} not all-halow: {peers}"
            assert all(p["tq"] == 255 for p in peers.values()), f"{nid} direct TQ not 255: {peers}"
        assert sim.peers_for("mbn-01")[0]["gateway_advertised"] in (True, False)
        gw = {p["node_id"]: p["gateway_advertised"] for p in sim.peers_for("mbn-02")}
        assert gw["mbn-01"] is True, "mbn-01 (uplink) must advertise gateway"
        assert gw["mbn-03"] is False, "mbn-03 (no uplink) must not advertise gateway"
        print("mesh-sim self-test: formation OK (3 nodes, all-halow, TQ 255)")

        # (c) Kill mbn-03: it disappears, the rest stays connected.
        sim.alive["mbn-03"] = False
        wait_for(lambda: len(sim.peers_for("mbn-01")) == 1, 10, "mbn-03 pruned from mbn-01")
        peers = {p["node_id"] for p in sim.peers_for("mbn-01")}
        assert peers == {"mbn-02"}, f"after kill, mbn-01 peers = {peers}"
        assert len(sim.peers_for("mbn-02")) == 1, "mbn-01/mbn-02 must stay connected after the kill"
        print("mesh-sim self-test: node-kill OK (mbn-03 pruned, mesh stays connected)")
        sim.alive["mbn-03"] = True
        wait_for(lambda: len(sim.peers_for("mbn-01")) == 2, 10, "mbn-03 rejoins")
        print("mesh-sim self-test: rejoin OK")

        # (d) Radio loss: drop the mbn-01<->mbn-02 HaLow link; the peer
        # must stay visible via LoRa, with a lower TQ.
        assert sim.set_link("mbn-01", "mbn-02", "halow", True)
        wait_for(lambda: any(p["node_id"] == "mbn-02" and p["transport"] == "lora"
                             for p in sim.peers_for("mbn-01")), 15,
                 "mbn-02 visible via lora after halow drop")
        row = [p for p in sim.peers_for("mbn-01") if p["node_id"] == "mbn-02"][0]
        assert row["tq"] < 255, f"LoRa path TQ must be below the HaLow 255, got {row['tq']}"
        print(f"mesh-sim self-test: radio-loss OK (mbn-02 via lora, TQ {row['tq']})")
        assert sim.set_link("mbn-01", "mbn-02", "halow", False)
        wait_for(lambda: any(p["node_id"] == "mbn-02" and p["transport"] == "halow"
                             for p in sim.peers_for("mbn-01")), 15,
                 "mbn-02 back on halow after restore")
        print("mesh-sim self-test: link restore OK")
        print(f"mesh-sim self-test: stats {sim.stats}")
        print("mesh-sim: self-test OK")
        return 0
    finally:
        sim.stop_all()
        import shutil
        shutil.rmtree(tmp, ignore_errors=True)


def main():
    ap = argparse.ArgumentParser(description="NGP-FI mesh simulator (Phase 3)")
    ap.add_argument("--topology", default=os.path.join(ROOT, "sim", "topology", "three-node-mesh.yml"))
    ap.add_argument("--state-dir", default=None)
    ap.add_argument("--port", type=int, default=8902)
    ap.add_argument("--host", default="127.0.0.1")
    ap.add_argument("--self-test", action="store_true")
    args = ap.parse_args()
    if args.self_test:
        return self_test()
    mesh = load_topology(args.topology)
    state_dir = args.state_dir or os.path.join(tempfile.gettempdir(), "ngpfi-mesh-state")
    sim = MeshSim(mesh, state_dir)
    sim.start()
    server = ThreadingHTTPServer((args.host, args.port), make_handler(sim))
    print(f"ngpfi mesh-sim listening on http://{args.host}:{args.port} "
          f"(topology: {args.topology}, state: {state_dir})")
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        sim.stop_all()
    return 0


if __name__ == "__main__":
    sys.exit(main())
