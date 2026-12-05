#!/bin/sh
# NGP-FI integration test: installer idempotency (Phase 0).
# Runs each installer twice with --dry-run; the two runs must produce
# identical output and exit 0. A real (non-dry-run) run is only done
# against a scratch state dir, never against the live system.
# Usage: tests/integration/installers-idempotency.sh
set -eu
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
fail=0
for inst in install-gateway.sh install-edge.sh install-mbn.sh install-controller.sh; do
    out1="$("$ROOT/installers/$inst" --dry-run --state-dir "$ROOT/.tmp-test-state" 2>&1)" || fail=1
    out2="$("$ROOT/installers/$inst" --dry-run --state-dir "$ROOT/.tmp-test-state" 2>&1)" || fail=1
    if [ "$out1" != "$out2" ]; then
        echo "FAIL: $inst --dry-run output differs between runs"
        fail=1
    else
        echo "PASS: $inst --dry-run idempotent"
    fi
done
rm -rf "$ROOT/.tmp-test-state"
exit "$fail"
