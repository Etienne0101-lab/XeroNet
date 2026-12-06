#!/usr/bin/env python3
"""NGP-FI chaos test: mesh formation, node removal, radio loss
(Phase 3, Gate G3 a/c/d).

Drives the REAL mesh simulator (sim/mesh-simulator/mesh_sim.py — real
OGM exchange, TQ, purge) against the REAL `ngpfi mesh peers` CLI:

  (a) Three simulated MBNs form a BATMAN-adv mesh: every node sees the
      other two, over HaLow, TQ 255 direct.
  (c) Kill one MBN mid-test: `ngpfi mesh peers` converges — the removed
      node disappears and the remaining mesh stays connected.
  (d) Node-kill (same kill, asserted as its own check group) and
      radio-loss: drop the HaLow link between two nodes and the peer
      stays visible via the LoRa path (transport=lora, TQ dropped);
      restore the link and it returns to HaLow.

The mesh sim writes mesh-peers.json into a temp state dir; the CLI
reads exactly that file, so the assertions are on the CLI's real
output, not on the sim's internals.

Usage: python3 tests/chaos/mesh-chaos.py [--root REPO] [--bin PATH]
Exit 0: all checks pass. Exit 1: a check failed (named).
"""
import argparse
import json
import os
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
MESH_SIM = os.path.join(ROOT, "sim", "mesh-simulator", "mesh_sim.py")
TOPOLOGY = os.path.join(ROOT, "sim", "topology", "three-node-mesh.yml")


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


class MeshEnv:
    def __init__(self, ngpfi, port=None):
        self.ngpfi = ngpfi
        self.port = port if port is not None else _free_port()
        self.tmp = tempfile.mkdtemp(prefix="ngpfi-mesh-chaos-")
        self.state_dir = os.path.join(self.tmp, "state")
        os.makedirs(self.state_dir)
        self.proc = None
        self.log = None

    def start(self):
        self.log = open(os.path.join(self.tmp, "mesh-sim.log"), "w")
        self.proc = subprocess.Popen(
            [sys.executable, MESH_SIM, "--topology", TOPOLOGY,
             "--state-dir", self.state_dir, "--port", str(self.port)],
            stdout=self.log, stderr=subprocess.STDOUT)
        deadline = time.time() + 10
        while True:
            if self.proc.poll() is not None:
                raise CheckFailed("mesh sim exited at startup")
            try:
                http("GET", self.port, "/status")
                break
            except Exception:
                if time.time() > deadline:
                    raise CheckFailed("mesh sim did not start")
                time.sleep(0.2)

    def stop(self):
        if self.proc is not None and self.proc.poll() is None:
            self.proc.terminate()
            try:
                self.proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                self.proc.kill()
        if self.log is not None:
            self.log.close()
        import shutil
        shutil.rmtree(self.tmp, ignore_errors=True)

    def cli_peers(self):
        r = subprocess.run([self.ngpfi, "--json", "mesh", "peers",
                            "--state-dir", self.state_dir],
                           capture_output=True, text=True, timeout=30)
        if r.returncode == 4:
            # Degraded, not an error: the mesh state file is missing
            # or the table is still empty (sim starting up, no OGMs
            # heard yet — the CLI reports this as exit 4 with an empty
            # peer list by design). The wait_* loops keep polling
            # until peers appear; only a real failure aborts.
            try:
                return json.loads(r.stdout)["data"]["peers"]
            except Exception:
                return []
        if r.returncode != 0:
            raise CheckFailed(f"ngpfi mesh peers exited {r.returncode}: {r.stderr.strip()}")
        return json.loads(r.stdout)["data"]["peers"]

    def wait_cli_peers(self, want, timeout, desc):
        """Wait until the CLI peer table (by node id) equals want."""
        deadline = time.time() + timeout
        last = None
        while time.time() < deadline:
            last = {p["node_id"]: p for p in self.cli_peers()}
            if set(last) == set(want):
                return last
            time.sleep(0.5)
        raise CheckFailed(f"timed out after {timeout}s waiting for CLI peers {sorted(want)} "
                          f"({desc}); last={sorted(last or {})}")

    def wait_peer_transport(self, node_id, transport, timeout, desc):
        deadline = time.time() + timeout
        last = None
        while time.time() < deadline:
            last = {p["node_id"]: p for p in self.cli_peers()}
            if node_id in last and last[node_id]["transport"] == transport:
                return last[node_id]
            time.sleep(0.5)
        raise CheckFailed(f"timed out after {timeout}s waiting for {node_id} via {transport} "
                          f"({desc}); last={last}")


def main():
    ap = argparse.ArgumentParser(description="NGP-FI mesh chaos test (Phase 3)")
    ap.add_argument("--root", default=None)
    ap.add_argument("--bin", default=None)
    args = ap.parse_args()
    root = args.root or ROOT
    ngpfi = args.bin or os.path.join(root, "bin", "ngpfi")
    if not os.path.isfile(ngpfi):
        print(f"SKIP: ngpfi binary not found at {ngpfi} — run `make build` first")
        return 2

    env = MeshEnv(ngpfi)
    try:
        env.start()

        # --- (a) Formation: three MBNs, all visible, all HaLow ---
        peers = env.wait_cli_peers(["mbn-02", "mbn-03"], 30,
                                   "mesh formation (observer mbn-01)")
        check("(a) three MBNs form a mesh (observer mbn-01 sees mbn-02 + mbn-03)",
              set(peers) == {"mbn-02", "mbn-03"}, str(sorted(peers)))
        check("(a) all peers over HaLow at formation",
              all(p["transport"] == "halow" for p in peers.values()),
              str({k: v["transport"] for k, v in peers.items()}))
        check("(a) direct neighbours at TQ 255",
              all(p["tq"] == 255 and p["direct"] for p in peers.values()),
              str({k: (v["tq"], v["direct"]) for k, v in peers.items()}))
        check("(a) mbn-01 advertises a gateway (it has an uplink)",
              peers["mbn-02"]["gateway_advertised"] is False
              and any(p["gateway_advertised"] for p in
                      http("GET", env.port, "/peers?node=mbn-02")["peers"]
                      if p["node_id"] == "mbn-01"),
              "mbn-02's table must show mbn-01 gateway_advertised=true")

        # --- (c) Node removal: kill mbn-03 mid-test ---
        t0 = time.time()
        http("POST", env.port, "/nodes/mbn-03/kill")
        peers = env.wait_cli_peers(["mbn-02"], 30, "mbn-03 pruned after kill")
        dt = time.time() - t0
        check("(c) removed node disappears from `ngpfi mesh peers`",
              "mbn-03" not in peers, f"after {dt:.1f}s")
        check("(c) remaining mesh stays connected (mbn-01 <-> mbn-02)",
              set(peers) == {"mbn-02"} and peers["mbn-02"]["transport"] == "halow",
              str(peers))
        check("(c) removal converges inside the purge window",
              dt <= 15, f"{dt:.1f}s (OGM purge 5 s + CLI read)")

        # --- (d) Node-kill, stated as its own check: the kill above ---
        check("(d) node-kill: mesh survives a mid-test node loss",
              len(peers) == 1 and "mbn-02" in peers, str(sorted(peers)))

        # Heal: mbn-03 rejoins (the mesh is self-healing, not just
        # fail-once — a restart must re-converge).
        http("POST", env.port, "/nodes/mbn-03/start")
        peers = env.wait_cli_peers(["mbn-02", "mbn-03"], 30, "mbn-03 rejoins")
        check("(d) killed node rejoins and the mesh re-converges",
              set(peers) == {"mbn-02", "mbn-03"}, str(sorted(peers)))

        # --- (d) Radio loss: drop the mbn-01 <-> mbn-02 HaLow link ---
        t0 = time.time()
        http("POST", env.port, "/links/mbn-01/mbn-02/down", {"transport": "halow"})
        row = env.wait_peer_transport("mbn-02", "lora", 30,
                                      "LoRa path takes over after HaLow drop")
        dt = time.time() - t0
        check("(d) HaLow link dropped -> LoRa path takes over",
              row["transport"] == "lora", f"after {dt:.1f}s, TQ {row['tq']}")
        check("(d) LoRa path scores below the HaLow path (TQ dropped)",
              row["tq"] < 255, f"TQ {row['tq']}")
        check("(d) the mesh stays connected over LoRa (peer still listed)",
              row["node_id"] == "mbn-02" and row["hops"] == 0,
              f"hops={row['hops']}")
        # Restore: the peer returns to HaLow.
        http("POST", env.port, "/links/mbn-01/mbn-02/up", {"transport": "halow"})
        row = env.wait_peer_transport("mbn-02", "halow", 30, "HaLow restored")
        check("(d) HaLow restored -> peer returns to HaLow at TQ 255",
              row["transport"] == "halow" and row["tq"] == 255, str(row))

        st = http("GET", env.port, "/status")
        print(f"\nMESH CHAOS PASS: formation + removal + rejoin + radio-loss "
              f"(sim stats: {st['stats']})")
        return 0
    except CheckFailed as e:
        print(f"\nMESH CHAOS FAIL: {e}")
        return 1
    finally:
        env.stop()


if __name__ == "__main__":
    sys.exit(main())
