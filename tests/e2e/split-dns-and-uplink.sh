#!/bin/sh
# NGP-FI e2e test: split DNS + uplink failover via P3 (Phase 1, Gate G1 a/b).
# Runs tests/e2e/split-dns-and-uplink.py. Needs dnsmasq + dig and a built
# ./bin/ngpfi (run `make build` first). Exits 2 when a required tool is
# missing (the make sim wrapper reports that as a skip, not a pass).
# Usage: tests/e2e/split-dns-and-uplink.sh
set -eu
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
exec python3 "$ROOT/tests/e2e/split-dns-and-uplink.py" --root "$ROOT"
