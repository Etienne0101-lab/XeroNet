#!/usr/bin/env python3
"""Shared harness for NGP-FI chaos tests (Phase 2, Gate G2).

Starts the real fault injector + the real `ngpfi daemon` (sim prober,
sim routing, 1 s probe interval) against the real nyc-wifi-gateway
config, and polls the daemon's state files. No mocks: the injector is
the fault source, the daemon is the system under test, and the state
files + ngpfi.log are the assertions' evidence.

Usage (imported, not run directly):
    from chaos_lib import ChaosEnv
    env = ChaosEnv()
    env.start()
    ...
    env.stop()
"""
import json
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
NGPFI = os.path.join(ROOT, "bin", "ngpfi")
INJECTOR = os.path.join(ROOT, "sim", "uplink-fault-injector", "fault-injector.py")
CONFIG = os.path.join(ROOT, "config", "examples", "nyc-wifi-gateway.yaml")


def _free_port():
    """An ephemeral loopback port, so concurrent runs (chaos + soak)
    can never share one injector. The old hardcoded 18902 let a
    second run silently drive the first run's injector — its POSTs
    then looked like real tier flapping in the first run's evidence
    (2026-12-05: a concurrent `make chaos` corrupted a live soak)."""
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


class ChaosEnv:
    """One injector + one daemon, in a temp dir, 1 s probes.

    config: deployment config path (default nyc-wifi-gateway.yaml).
    controller: run the daemon with --controller (Phase 5 loop + API).
    node_id: this host's node id for health attribution (--node-id).
    """

    def __init__(self, port=None, config=None, controller=False, node_id=None):
        # Default: a fresh ephemeral port per run. An explicit port is
        # allowed for debugging, but two runs on one port is a
        # collision, not a feature — see _free_port.
        self.port = port if port is not None else _free_port()
        # Phase 4: the daemon's /metrics and deadmesh bridge also get
        # ephemeral loopback ports (never the 9100/1080 defaults, so a
        # chaos run can never collide with a live daemon — or with
        # node_exporter on 9100).
        self.metrics_port = _free_port()
        self.deadmesh_port = _free_port()
        self.tmp = tempfile.mkdtemp(prefix="ngpfi-chaos-")
        self.state_dir = os.path.join(self.tmp, "state")
        self.config = config or CONFIG
        self.controller = controller
        self.node_id = node_id
        os.makedirs(self.state_dir)
        self.injector_proc = None
        self.daemon_proc = None
        self.daemon_log = None
        # Extra env for the daemon (e.g. NGPFI_DTN_HOOK). Set before
        # start(); restart_daemon() reuses it.
        self.extra_env = {}

    # --- lifecycle ---

    def start_daemon(self):
        """Start (or restart) the daemon against the same state dir,
        injector, and ephemeral ports. Used by start() and by the
        Phase 4 reboot test (kill -9 + restart with the queue intact)."""
        self.daemon_log = open(os.path.join(self.tmp, "daemon.log"), "w")
        env = dict(os.environ)
        env.update(self.extra_env)
        cmd = [NGPFI, "daemon", "--config", self.config,
             "--prober", "sim", "--routing", "sim",
             "--probe-interval", "1",
             "--fault-injector", f"http://127.0.0.1:{self.port}",
             "--metrics-addr", f"127.0.0.1:{self.metrics_port}",
             "--deadmesh-listen", f"127.0.0.1:{self.deadmesh_port}",
             "--state-dir", self.state_dir]
        if self.controller:
            cmd.append("--controller")
        if self.node_id:
            cmd += ["--node-id", self.node_id]
        self.daemon_proc = subprocess.Popen(
            cmd, stdout=self.daemon_log, stderr=subprocess.STDOUT, env=env)
        # The daemon must be alive and writing state.
        self.wait_for(lambda: os.path.exists(self.probe_state_path()),
                      timeout=10, desc="daemon writes probe-state.json")
        check("daemon alive", self.daemon_proc.poll() is None)

    def start(self):
        inj_log = open(os.path.join(self.tmp, "injector.log"), "w")
        self.injector_proc = subprocess.Popen(
            [sys.executable, INJECTOR, "--port", str(self.port),
             "--state-file", os.path.join(self.tmp, "fault-state.json")],
            stdout=inj_log, stderr=subprocess.STDOUT)
        deadline = time.time() + 10
        while True:
            # Fail fast if OUR injector died (e.g. its port was taken):
            # without this, the GET below can succeed against ANOTHER
            # run's injector on the same port and we would silently
            # drive — and corrupt — that run's evidence.
            if self.injector_proc.poll() is not None:
                raise CheckFailed("fault injector exited at startup (port in use?)")
            try:
                http("GET", self.port, "/status")
                break
            except Exception:
                if time.time() > deadline:
                    raise CheckFailed("fault injector did not start")
                time.sleep(0.2)
        self.start_daemon()

    def kill9_daemon(self):
        """Hard-kill the daemon (SIGKILL, no cleanup) — the Phase 4
        reboot test's simulated power loss. The queue must survive."""
        if self.daemon_proc is not None and self.daemon_proc.poll() is None:
            self.daemon_proc.kill()
            self.daemon_proc.wait(timeout=5)
        if self.daemon_log is not None:
            self.daemon_log.close()
            self.daemon_log = None

    def restart_daemon(self):
        """Restart the daemon after a kill -9 (same state dir, same
        ports, same env). The DTN store replays the WAL on open."""
        self.start_daemon()

    def stop(self):
        for proc in (self.daemon_proc, self.injector_proc):
            if proc is not None and proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    proc.kill()
        if self.daemon_log is not None:
            self.daemon_log.close()
        shutil.rmtree(self.tmp, ignore_errors=True)

    # --- injector ---

    def tier_down(self, tier):
        http("POST", self.port, f"/tiers/{tier}/down")

    def tier_up(self, tier):
        http("POST", self.port, f"/tiers/{tier}/up")

    def wifi_down(self, nid):
        http("POST", self.port, f"/wifi/{nid}/down")

    def wifi_up(self, nid):
        http("POST", self.port, f"/wifi/{nid}/up")

    def wifi_degrade(self, nid, **kw):
        http("POST", self.port, f"/wifi/{nid}/degrade", kw)

    def wifi_portal(self, nid, state):
        http("POST", self.port, f"/wifi/{nid}/portal", {"state": state})

    def reset(self):
        http("POST", self.port, "/reset")

    def wifi_state(self):
        return http("GET", self.port, "/wifi")["networks"]

    # --- daemon state files ---

    def probe_state_path(self):
        return os.path.join(self.state_dir, "probe-state.json")

    def probe_state(self):
        with open(self.probe_state_path()) as f:
            return json.load(f)

    def optimizer_state(self):
        with open(os.path.join(self.state_dir, "optimizer-state.json")) as f:
            return json.load(f)

    def routing_model(self):
        with open(os.path.join(self.state_dir, "routing-model.json")) as f:
            return json.load(f)

    def dtn_enabled(self):
        return os.path.exists(os.path.join(self.state_dir, "dtn-enabled"))

    # --- Phase 4: DTN queue, deliveries, metrics, deadmesh ---

    def dtn_queue(self):
        """The DTN queue snapshot (dtn-queue.json); missing = empty."""
        p = os.path.join(self.state_dir, "dtn-queue.json")
        if not os.path.exists(p):
            return {"bundles": []}
        with open(p) as f:
            return json.load(f)

    def dtn_depth(self):
        return len(self.dtn_queue().get("bundles", []))

    def deliveries(self):
        """The DTN delivery audit log, in flush order."""
        p = os.path.join(self.state_dir, "dtn-deliveries.jsonl")
        if not os.path.exists(p):
            return []
        out = []
        with open(p) as f:
            for line in f:
                line = line.strip()
                if line:
                    out.append(json.loads(line))
        return out

    def metrics_text(self):
        """GET /metrics from the daemon (ephemeral port)."""
        url = f"http://127.0.0.1:{self.metrics_port}/metrics"
        with urllib.request.urlopen(url, timeout=5) as r:
            return r.read().decode()

    # --- Phase 5: alerts + API ---

    def alerts(self):
        """alerts.json; missing = no alerts firing yet."""
        p = os.path.join(self.state_dir, "alerts.json")
        if not os.path.exists(p):
            return {"firing": []}
        with open(p) as f:
            return json.load(f)

    def api_get(self, path):
        """GET one /api/v1/* endpoint from the daemon; returns
        (status_code, envelope dict)."""
        url = f"http://127.0.0.1:{self.metrics_port}{path}"
        try:
            with urllib.request.urlopen(url, timeout=5) as r:
                return r.status, json.loads(r.read() or b"{}")
        except urllib.error.HTTPError as e:
            return e.code, json.loads(e.read() or b"{}")

    def api_post(self, path, body):
        """POST one /api/v1/* endpoint; returns (status, envelope)."""
        url = f"http://127.0.0.1:{self.metrics_port}{path}"
        data = json.dumps(body).encode()
        req = urllib.request.Request(url, data=data, method="POST")
        req.add_header("Content-Type", "application/json")
        try:
            with urllib.request.urlopen(req, timeout=5) as r:
                return r.status, json.loads(r.read() or b"{}")
        except urllib.error.HTTPError as e:
            return e.code, json.loads(e.read() or b"{}")

    def deadmesh_state(self):
        """deadmesh-state.json; missing = inactive ({})."""
        p = os.path.join(self.state_dir, "deadmesh-state.json")
        if not os.path.exists(p):
            return {}
        with open(p) as f:
            return json.load(f)

    def tcp_connectable(self, addr, timeout=2):
        """True when a TCP connect to host:port succeeds."""
        host, port = addr.rsplit(":", 1)
        try:
            with socket.create_connection((host, int(port)), timeout=timeout):
                return True
        except OSError:
            return False

    def events(self):
        path = os.path.join(self.state_dir, "ngpfi.log")
        if not os.path.exists(path):
            return []
        out = []
        with open(path) as f:
            for line in f:
                line = line.strip()
                if line:
                    out.append(json.loads(line))
        return out

    def switch_events(self):
        return [e for e in self.events() if e.get("event") == "switch-to"]

    # --- waiting ---

    def wait_for(self, pred, timeout, desc):
        deadline = time.time() + timeout
        last = None
        while time.time() < deadline:
            try:
                if pred():
                    return True
            except Exception as e:  # state file mid-write, injector hiccup
                last = e
            time.sleep(0.25)
        raise CheckFailed(f"timed out after {timeout}s waiting for: {desc} (last: {last})")

    def wait_active(self, tier, timeout=15):
        self.wait_for(lambda: self.probe_state().get("active") == tier,
                      timeout=timeout, desc=f"active == {tier}")

    def active(self):
        return self.probe_state().get("active")

    def transitions(self):
        return self.probe_state().get("transitions", -1)

    def run_cli(self, *args):
        return subprocess.run([NGPFI, *args, "--state-dir", self.state_dir],
                              capture_output=True, text=True, timeout=30)
