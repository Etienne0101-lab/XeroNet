#!/bin/sh
# NGP-FI e2e test: render determinism (Phase 0).
# Renders the full five-node example twice into separate dirs and diffs
# them recursively. Any difference fails the gate.
# Usage: tests/e2e/render-determinism.sh [path-to-ngpfi-binary]
set -eu
BIN="${1:-./bin/ngpfi}"
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
A="$(mktemp -d)"; B="$(mktemp -d)"
trap 'rm -rf "$A" "$B"' EXIT
"$BIN" render "$ROOT/config/examples/full-five-node.yaml" --out "$A" >/dev/null
"$BIN" render "$ROOT/config/examples/full-five-node.yaml" --out "$B" >/dev/null
if diff -r "$A" "$B" >/dev/null; then
    echo "PASS: render is byte-identical across runs ($(find "$A" -type f | wc -l) files)"
else
    echo "FAIL: render output differs between runs"
    diff -r "$A" "$B" || true
    exit 1
fi
