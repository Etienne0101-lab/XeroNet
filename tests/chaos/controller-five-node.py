#!/usr/bin/env python3
"""NGP-FI chaos test: 5-node controller provisioning (Phase 5, G5-a).

Renders config/examples/full-five-node.yaml with the real binary and
asserts: 5 nodes, all 4 roles present (gn-01, mbn-01, mbn-02, en-01,
cn-01), inventory.json lists exactly those 5 ids, both Grafana
dashboards parse as JSON and every panel target references only the
§4 metrics, alert-rules.yml parses and every expr references only
§4 metrics, playbook.yml contains no {{ literals, apply --root
<sandbox> applies idempotently (2nd run 0 changed), then starts a
controller daemon (--controller, sim prober/routing, ephemeral
metrics port) and asserts GET /api/v1/health lists 5 nodes and
GET /api/v1/controller/inventory returns the same 5 ids.

The daemon runs against a TEMP COPY of the 5-node config with the
optimizer block added (full-five-node.yaml itself is not edited —
it ships without a Wi-Fi client interface, so a daemon on the
pristine file would write no optimizer-state.json and the live
scrape below could not show ngpfi_optimizer_score). The 5 node ids
are identical in the copy, so the health/inventory assertions are
the same. The live scrape (G5-b evidence) runs against that daemon.

Usage: python3 tests/chaos/controller-five-node.py [--root REPO]
Exit 0: all checks pass. Exit 1: a check failed (named).
"""
import argparse
import json
import os
import re
import subprocess
import sys
import tempfile
import urllib.request

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from chaos_lib import ChaosEnv, CheckFailed, check  # noqa: E402

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
NGPFI = os.path.join(ROOT, "bin", "ngpfi")
CONFIG = os.path.join(ROOT, "config", "examples", "full-five-node.yaml")

# §4 metric allow-list (ADR-027): the only metric names a dashboard
# query or an alert-rule expr may reference. ngpfi_dtn_queue_depth
# never existed and must be caught.
KNOWN_METRICS = {
    "up",
    "ngpfi_uplink_healthy", "ngpfi_uplink_active", "ngpfi_uplink_latency_ms",
    "ngpfi_uplink_transitions_total", "ngpfi_p1_source_info",
    "ngpfi_optimizer_score", "ngpfi_optimizer_selected",
    "ngpfi_optimizer_candidates", "ngpfi_optimizer_enabled",
    "ngpfi_mesh_peers", "ngpfi_mesh_peer_tq",
    "ngpfi_deadmesh_active", "ngpfi_ha_master", "ngpfi_alerts_firing",
    "dtn_queue_depth", "dtn_oldest_bundle_age_seconds",
    "dtn_bundles_enqueued_total", "dtn_bundles_flushed_total",
}
PROMQL_WORDS = {"and", "or", "unless", "by", "without", "on", "ignoring",
                "group_left", "group_right", "sum", "rate", "changes",
                "increase", "avg", "min", "max", "count"}


def metric_tokens(expr):
    """Metric-like identifiers in a PromQL expr, minus label selectors,
    grouping clauses, keywords and function names."""
    for kw in ("on(", "ignoring(", "by(", "without(", "group_left(", "group_right("):
        while kw in expr:
            i = expr.index(kw)
            depth, j = 0, i + len(kw) - 1
            while j < len(expr):
                if expr[j] == "(":
                    depth += 1
                elif expr[j] == ")":
                    depth -= 1
                    if depth == 0:
                        break
                j += 1
            if j >= len(expr):
                break
            expr = expr[:i] + " " + expr[j + 1:]
    while "{" in expr:
        i = expr.index("{")
        j = expr.find("}", i)
        if j < 0:
            break
        expr = expr[:i] + " " + expr[j + 1:]
    out = []
    for tok in re.split(r"[^A-Za-z0-9_:]+", expr):
        if not tok or tok in PROMQL_WORDS or tok[0].isdigit():
            continue
        out.append(tok)
    return out


def main():
    ap = argparse.ArgumentParser(description="NGP-FI 5-node controller test (Phase 5, G5-a)")
    ap.add_argument("--root", default=None)
    args = ap.parse_args()
    root = args.root or ROOT
    ngpfi = os.path.join(root, "bin", "ngpfi")
    config = os.path.join(root, "config", "examples", "full-five-node.yaml")
    tmp = tempfile.mkdtemp(prefix="ngpfi-ctrl5-")
    env = None
    try:
        # --- render the pristine 5-node config ---
        outdir = os.path.join(tmp, "out")
        r = subprocess.run([ngpfi, "render", config, "--out", outdir],
                           capture_output=True, text=True, timeout=60)
        check("render full-five-node.yaml exits 0", r.returncode == 0, r.stderr.strip())
        cn_dir = os.path.join(outdir, "cn-01")
        check("controller node renders", os.path.isdir(cn_dir))
        with open(os.path.join(cn_dir, "inventory.json")) as f:
            inv = json.load(f)
        ids = [n["id"] for n in inv["nodes"]]
        check("inventory lists exactly the 5 node ids",
              ids == ["gn-01", "mbn-01", "mbn-02", "en-01", "cn-01"], str(ids))
        roles = {n["role"] for n in inv["nodes"]}
        check("all 4 roles present", roles == {"gateway", "mesh_backbone", "edge", "controller"}, str(roles))
        check("inventory mgmt IPs are unique",
              len({n["mgmt_ip"] for n in inv["nodes"]}) == 5)
        check("gn-01 mgmt IP is 10.20.99.1 (firstHost rule)",
              inv["nodes"][0]["mgmt_ip"] == "10.20.99.1")
        check("single-gateway inventory has no HA pair", inv.get("ha_pair") is None)
        check("inventory generated_from names the config",
              inv["generated_from"].endswith("full-five-node.yaml"), inv["generated_from"])

        # --- dashboards: valid JSON, §4 metrics only ---
        for name, uid in (("grafana/ngpfi-uplink.json", "ngpfi-uplink"),
                          ("grafana/ngpfi-dtn-deadmesh.json", "ngpfi-dtn")):
            with open(os.path.join(cn_dir, name)) as f:
                dash = json.load(f)
            check(f"dashboard {name} parses as JSON", True)
            check(f"dashboard {name} uid is {uid}", dash["uid"] == uid, dash.get("uid"))
            exprs = []
            for p in dash["panels"]:
                for t in p.get("targets", []):
                    exprs.append(t["expr"])
            check(f"dashboard {name} has at least 7 panels", len(dash["panels"]) >= 7,
                  f"{len(dash['panels'])} panels")
            bad = [t for e in exprs for t in metric_tokens(e) if t not in KNOWN_METRICS]
            check(f"dashboard {name} queries reference only §4 metrics", not bad,
                  f"unknown metrics: {bad}" if bad else "")
            check(f"dashboard {name} has no {{{{...}}}} placeholder",
                  "{{" not in json.dumps(dash))

        # --- alert rules: parse, §4 metrics only ---
        try:
            import yaml
        except ImportError:
            raise CheckFailed("PyYAML is required for the alert-rules check")
        with open(os.path.join(cn_dir, "alert-rules.yml")) as f:
            rules_doc = yaml.safe_load(f)
        rules = [r for g in rules_doc["groups"] for r in g["rules"]]
        check("alert-rules.yml has 8 rules", len(rules) == 8, f"{len(rules)} rules")
        names = {r["alert"] for r in rules}
        for want in ("GatewayDown", "UplinkTierDown", "AllUplinksDown",
                     "DTNBacklogHigh", "DTNOldestBundleStale",
                     "DeadmeshActiveWhileUplinkUp", "HAPromotion",
                     "OptimizerNoCandidates"):
            check(f"alert rule {want} present", want in names)
        bad = [(r["alert"], t) for r in rules for t in metric_tokens(r["expr"])
               if t not in KNOWN_METRICS]
        check("alert-rule exprs reference only §4 metrics", not bad, str(bad))

        # --- playbook: no placeholders ---
        with open(os.path.join(cn_dir, "playbook.yml")) as f:
            playbook = f.read()
        check("playbook.yml has no {{ literals", "{{" not in playbook)
        check("playbook.yml names the real config file",
              "ngpfi render full-five-node.yaml" in playbook)

        # --- apply --root idempotency (2nd run 0 changed) ---
        sandbox = os.path.join(tmp, "root")
        r1 = subprocess.run([ngpfi, "apply", config, "--root", sandbox],
                            capture_output=True, text=True, timeout=60)
        check("apply --root run 1 exits 0", r1.returncode == 0, r1.stderr.strip())
        r2 = subprocess.run([ngpfi, "apply", config, "--root", sandbox],
                            capture_output=True, text=True, timeout=60)
        check("apply --root run 2 exits 0", r2.returncode == 0, r2.stderr.strip())
        check("apply --root run 2 reports 0 changed", "0 changed" in (r2.stdout + r2.stderr),
              (r2.stdout + r2.stderr).strip().splitlines()[-1] if (r2.stdout + r2.stderr).strip() else "")

        # --- controller daemon (temp config copy + optimizer) ---
        import yaml
        with open(config) as f:
            cfg_doc = yaml.safe_load(f)
        cfg_doc["nodes"][0]["interfaces"]["wlan"] = "wlan0"
        cfg_doc["nodes"][0].setdefault("radios", []).append("wifi")
        cfg_doc["uplink"]["optimizer"] = {
            "enabled": True, "wifi_interface": "wlan0", "portal_auto_auth": False}
        daemon_cfg = os.path.join(tmp, "five-node-opt.yaml")
        with open(daemon_cfg, "w") as f:
            yaml.safe_dump(cfg_doc, f, sort_keys=False)
        env = ChaosEnv(config=daemon_cfg, controller=True, node_id="gn-01")
        env.start()
        try:
            env.wait_active("P1", timeout=15)
            check("controller daemon reaches P1", True)
            # /api/v1/health lists 5 nodes.
            code, health = env.api_get("/api/v1/health")
            check("GET /api/v1/health returns 200", code == 200, f"HTTP {code}")
            health_ids = [n["id"] for n in health["data"]["nodes"]]
            check("health lists the 5 node ids",
                  health_ids == ["gn-01", "mbn-01", "mbn-02", "en-01", "cn-01"], str(health_ids))
            check("local gateway is ok in health",
                  health["data"]["nodes"][0]["state"] == "ok",
                  str(health["data"]["nodes"][0]))
            # /api/v1/controller/inventory returns the same 5 ids.
            code, inv2 = env.api_get("/api/v1/controller/inventory")
            check("GET /api/v1/controller/inventory returns 200", code == 200, f"HTTP {code}")
            check("inventory API returns the same 5 ids",
                  [n["id"] for n in inv2["data"]["nodes"]] == health_ids)
            # Live scrape (G5-b): the §4 series exist on /metrics.
            text = env.metrics_text()
            for series in ("ngpfi_uplink_healthy", "ngpfi_uplink_active",
                           "ngpfi_uplink_latency_ms", "ngpfi_optimizer_score",
                           "ngpfi_p1_source_info"):
                check(f"live /metrics has {series}", series in text)
        finally:
            env.stop()
            env = None

        print("\nCONTROLLER FIVE-NODE PASS: 5 nodes provisioned from one config; "
              "inventory + dashboards + alert rules real; apply idempotent; "
              "controller API serves health + inventory; /metrics has the §4 series.")
        return 0
    except CheckFailed as e:
        print(f"\nCONTROLLER FIVE-NODE FAIL: {e}")
        return 1
    finally:
        if env is not None:
            env.stop()
        import shutil
        shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
