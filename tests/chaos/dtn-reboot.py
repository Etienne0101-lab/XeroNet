#!/usr/bin/env python3
"""NGP-FI chaos test: DTN queue survives a hard reboot (Phase 4, Gate G4).

Kills the REAL daemon with SIGKILL (no cleanup — the simulated power
loss) while the DTN queue is non-empty, verifies the queue is intact
from disk alone, restarts the daemon against the same state dir, and
verifies the bundles are still queued and then flush in priority
order. Evidence is written to tests/chaos/dtn-reboot-<timestamp>.md.

Scenario:
  a. On P1: enqueue three bundles (bulk, background, interactive).
  b. SIGKILL the daemon (kill -9, no graceful shutdown, no WAL flush
     beyond what fsync already did).
  c. From disk alone (no daemon running): dtn-queue.json still lists
     all three bundles with ids, destinations, priorities, and seq;
     payload files still exist under dtn/payloads/.
  d. Restart the daemon (same state dir): it replays the WAL, logs
     the recovered depth, and the queue still reports 3.
  e. Manual `dtn flush` delivers all three in priority order
     (interactive, bulk, background); the delivery log agrees.
"""
import datetime
import os
import shutil
import sys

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


def main():
    env = ChaosEnv()
    hook = os.path.join(env.tmp, "dtn-hook.sh")
    shutil.copy(HOOK_SRC, hook)
    os.chmod(hook, 0o755)
    env.extra_env = {"NGPFI_DTN_HOOK": hook}
    evidence = []
    ts = datetime.datetime.now(datetime.timezone.utc).strftime("%Y%m%d-%H%M%S")
    try:
        env.start()
        env.reset()
        env.wait_active("P1", timeout=10)
        pid_before = env.daemon_proc.pid

        # --- (a) enqueue three bundles ---
        enqueue(env, "ngpfi://node-42/inbox", "bulk", "bulk-one")
        enqueue(env, "ngpfi://node-42/inbox", "background", "bg-one")
        enqueue(env, "ngpfi://node-42/inbox", "interactive", "hi")
        q = env.dtn_queue()
        check("queue depth 3 before kill", env.dtn_depth() == 3, str(q))
        ids_before = [b["id"] for b in q["bundles"]]
        evidence.append(f"- enqueued before kill: {ids_before}")
        payloads_before = sorted(os.listdir(os.path.join(env.state_dir, "dtn", "payloads")))
        check("payload files on disk before kill",
              payloads_before == ["b-000001.bin", "b-000002.bin", "b-000003.bin"],
              str(payloads_before))

        # --- (b) hard kill: SIGKILL, no cleanup ---
        env.kill9_daemon()
        check("daemon is dead after SIGKILL", env.daemon_proc.poll() is not None)
        evidence.append(f"- daemon pid {pid_before} killed with SIGKILL (no graceful shutdown)")

        # --- (c) queue intact from disk alone (no daemon running) ---
        q = env.dtn_queue()
        got = [(b["id"], b["priority"], b["seq"]) for b in q["bundles"]]
        want = [("b-000001", "bulk", 1), ("b-000002", "background", 2),
                ("b-000003", "interactive", 3)]
        check("queue intact from disk after kill -9 (ids/priority/seq)",
              got == want, f"got {got}, want {want}")
        payloads_after = sorted(os.listdir(os.path.join(env.state_dir, "dtn", "payloads")))
        check("payload files intact after kill -9",
              payloads_after == payloads_before, str(payloads_after))
        evidence.append(f"- queue from disk after kill: {got}")
        evidence.append(f"- payload files after kill: {payloads_after}")

        # --- (d) restart the daemon: WAL replay, recovered depth ---
        env.restart_daemon()
        pid_after = env.daemon_proc.pid
        env.wait_active("P1", timeout=10)
        check("daemon alive after restart", env.daemon_proc.poll() is None)
        check("queue still depth 3 after daemon restart",
              env.dtn_depth() == 3, str(env.dtn_queue()))
        evidence.append(f"- daemon restarted as pid {pid_after}; queue depth after restart: 3")

        # --- (e) flush in priority order ---
        r = env.run_cli("dtn", "flush")
        check("dtn flush exits 0 after restart", r.returncode == 0, r.stderr.strip())
        check("queue empty after flush", env.dtn_depth() == 0)
        dels = env.deliveries()
        got_ids = [d["id"] for d in dels]
        want_ids = ["b-000003", "b-000001", "b-000002"]  # interactive, bulk, background
        check("flush order after reboot: interactive, bulk, background",
              got_ids == want_ids, f"got {got_ids}, want {want_ids}")
        evidence.append(f"- deliveries after restart (flush order): {got_ids}")

        print("dtn-reboot: PASS")
        verdict = "PASS"
    except Exception as e:  # noqa: BLE001 - evidence must land even on failure
        verdict = f"FAIL: {e}"
        raise
    finally:
        # Evidence artifact (committed): the run's timestamp, steps,
        # bundle ids, and verdict. The daemon log stays in the temp
        # dir (ephemeral); the artifact is the durable record.
        path = os.path.join(ROOT, "tests", "chaos", f"dtn-reboot-{ts}.md")
        with open(path, "w") as f:
            f.write("# DTN reboot-survival evidence (Phase 4, Gate G4)\n\n")
            f.write(f"- run: {ts} UTC\n")
            f.write("- test: `tests/chaos/dtn-reboot.py` — SIGKILL the daemon "
                    "with a non-empty DTN queue, verify the queue from disk, "
                    "restart, flush in priority order\n")
            f.write(f"- verdict: {verdict}\n\n")
            for line in evidence:
                f.write(line + "\n")
        print(f"evidence: {path}")
        env.stop()


if __name__ == "__main__":
    main()
