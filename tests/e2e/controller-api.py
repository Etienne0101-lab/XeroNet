#!/usr/bin/env python3
"""NGP-FI e2e test: controller API + web UI smoke (Phase 6).

Starts the real daemon (--controller, sim prober/routing, ephemeral
metrics port) against the nyc-wifi-gateway config, then GETs every
endpoint of §3 and asserts envelope shape + 200 (or the documented
degraded/412 shape); POSTs /api/v1/uplink/failover {"tier":"p2"} and
asserts failover-state.json says P2; GET / returns index.html
containing the five section ids; GET /static/app.js returns JS that
references /api/v1/health. Phase 6 (ADR-032): the services/logs/
doctor rows are implemented read-only — only the service start/stop
mutations stay 404 (CLI-only by design).

Usage: python3 tests/e2e/controller-api.py [--root REPO]
Exit 0: all checks pass. Exit 1: a check failed (named).
"""
import argparse
import json
import os
import sys
import urllib.request

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "chaos"))
from chaos_lib import ChaosEnv, CheckFailed, check  # noqa: E402

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))


def main():
    ap = argparse.ArgumentParser(description="NGP-FI controller API + UI smoke (Phase 6)")
    ap.add_argument("--root", default=None)
    args = ap.parse_args()
    root = args.root or ROOT
    env = None
    try:
        env = ChaosEnv(controller=True, node_id="gn-01")
        env.start()
        env.wait_active("P1", timeout=15)

        # --- GET every Phase 5 endpoint; envelope + status ---
        # (status, min-shape): 200 ok, or the documented degraded
        # shape (200 + status degraded) for endpoints whose state
        # file does not exist yet in this fresh state dir.
        gets = [
            ("/api/v1/version", "ok", {"version", "go", "os", "arch"}),
            ("/api/v1/health", None, {"provisioned", "overall", "nodes"}),
            ("/api/v1/uplink/status", None, {"active", "tiers"}),
            ("/api/v1/mesh/peers", None, {"peers"}),
            ("/api/v1/dtn/queue", "ok", {"total", "bundles"}),
            ("/api/v1/optimizer/status", None, {"candidates"}),
            ("/api/v1/deadmesh/status", None, {"active"}),
            ("/api/v1/alerts", None, {"firing"}),
            ("/api/v1/ha/status", None, {"state"}),
            ("/api/v1/services", "ok", {"services"}),
            ("/api/v1/logs", None, {"lines"}),
            ("/api/v1/doctor", None, {"checks"}),
            ("/api/v1/openapi.yaml", None, None),  # YAML, not an envelope
        ]
        for path, want_status, want_keys in gets:
            if path == "/api/v1/openapi.yaml":
                url = f"http://127.0.0.1:{env.metrics_port}{path}"
                with urllib.request.urlopen(url, timeout=5) as r:
                    body = r.read().decode()
                check("GET /api/v1/openapi.yaml returns 200 + the spec",
                      r.status == 200 and "/api/v1/health" in body and "bearerAuth" in body)
                continue
            code, env_body = env.api_get(path)
            check(f"GET {path} returns 200", code == 200, f"HTTP {code}")
            check(f"GET {path} returns the envelope", env_body.get("status") in ("ok", "degraded", "error"),
                  str(env_body)[:200])
            if want_status:
                check(f"GET {path} status is {want_status}", env_body.get("status") == want_status,
                      str(env_body.get("status")))
            if want_keys:
                data = env_body.get("data") or {}
                missing = want_keys - set(data.keys())
                check(f"GET {path} data has {sorted(want_keys)}", not missing, f"missing {missing}")

        # /api/v1/controller/inventory without a loaded config: the
        # nyc-wifi-gateway daemon HAS a config, so this is 200 here.
        # The 412 path is covered by the Go unit test (no config).
        code, inv = env.api_get("/api/v1/controller/inventory")
        check("GET /api/v1/controller/inventory returns 200 (config loaded)", code == 200, f"HTTP {code}")
        check("inventory lists the gateway node",
              any(n["id"] == "gn-01" for n in inv["data"]["nodes"]))

        # --- POST failover to P2; failover-state.json says P2 ---
        code, body = env.api_post("/api/v1/uplink/failover", {"tier": "p2", "sticky": False})
        check("POST /api/v1/uplink/failover returns 200", code == 200, f"HTTP {code}: {body}")
        check("failover response says active P2", body["data"]["active"] == "P2", str(body))
        with open(os.path.join(env.state_dir, "failover-state.json")) as f:
            fs = json.load(f)
        check("failover-state.json says P2", fs["Active"] == 2, str(fs.get("Active")))
        # Invalid tier -> 422.
        code, _ = env.api_post("/api/v1/uplink/failover", {"tier": "p9"})
        check("POST /api/v1/uplink/failover with a bad tier returns 422", code == 422, f"HTTP {code}")

        # --- web UI: index + app.js ---
        url = f"http://127.0.0.1:{env.metrics_port}/"
        with urllib.request.urlopen(url, timeout=5) as r:
            index = r.read().decode()
        check("GET / returns index.html", r.status == 200 and "<title>NGP-FI" in index)
        for section in ("health", "uplink", "optimizer", "dtn", "deadmesh", "alerts"):
            check(f"index.html has the {section} section", f'id="{section}"' in index)
        url = f"http://127.0.0.1:{env.metrics_port}/static/app.js"
        with urllib.request.urlopen(url, timeout=5) as r:
            js = r.read().decode()
        check("GET /static/app.js returns JS referencing /api/v1/health",
              r.status == 200 and "/api/v1/health" in js)

        # --- Phase 6 (ADR-032): service mutations stay CLI-only ---
        # POST start answers 404 with the envelope, never a stub 200.
        code, body = env.api_post("/api/v1/services/homedroid/start", {})
        check("POST /api/v1/services/<name>/start returns 404 (CLI-only)", code == 404, f"HTTP {code}")
        check("POST services start 404 carries the envelope", body.get("status") == "error")

        print("\nCONTROLLER API PASS: all 15 endpoints answer with "
              "the envelope; failover POST drives failover-state.json; "
              "the UI serves index + app.js; service mutations are 404.")
        return 0
    except CheckFailed as e:
        print(f"\nCONTROLLER API FAIL: {e}")
        return 1
    finally:
        if env is not None:
            env.stop()


if __name__ == "__main__":
    sys.exit(main())
