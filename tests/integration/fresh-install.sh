#!/bin/sh
# NGP-FI integration test: fresh-install smoke test (Phase 6, ADR-036).
#
# Installs NGP-FI from the RELEASE BUNDLE — not from the source tree —
# into a clean root, then smokes the installed binary. This is the
# "fresh host installs from the release bundle and passes a smoke
# test" leg of Gate G6. Honest scope note: this runs in a clean
# --root sandbox on this host (no full VM is available in this
# sandbox), so it proves the bundle is complete and the installers +
# binary work from a cold start — it does not prove a bare-metal boot.
# Steps:
#   1. `make release` (amd64 + arm64 tarballs + SHA256SUMS).
#   2. Extract the amd64 tarball to a fresh staging dir; assert the
#      bundle contains the binary, installers/, config/, SIGNING.md.
#   3. Run all 4 installers from the EXTRACTED tree with --root into
#      a fresh install root (NGPFI_BIN = the extracted binary).
#   4. Smoke the extracted binary against the extracted config:
#      version, validate, render (twice, byte-identical), doctor
#      (exit 0/3/4 with a report), health (degraded, unprovisioned).
#
# Usage: sh tests/integration/fresh-install.sh [--root REPO]
# Exit 0: pass. Exit 1: fail.
set -u
ROOT="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
GO="${GO:-$(command -v go || echo "$HOME/workspace/.tools/go/bin/go")}"
fail() { echo "FAIL: $1"; exit 1; }
pass() { echo "PASS: $1"; }

cd "$ROOT" || fail "cannot cd to $ROOT"
GO="$GO" make release >/tmp/ngpfi-fresh-install-build.log 2>&1 || { cat /tmp/ngpfi-fresh-install-build.log; fail "make release failed"; }
VERSION="$(sed -n 's/^VERSION[[:space:]]*?=[[:space:]]*//p' Makefile | head -n 1)"
[ -n "$VERSION" ] || fail "cannot read VERSION from Makefile"
TGZ="dist/ngpfi-$VERSION-linux-amd64.tar.gz"
test -f "$TGZ" || fail "release tarball missing: $TGZ"
test -f dist/SHA256SUMS || fail "dist/SHA256SUMS missing"
(cd dist && sha256sum -c SHA256SUMS >/dev/null 2>&1) || fail "SHA256SUMS does not verify"

STAGE="$(mktemp -d /tmp/ngpfi-fresh-stage.XXXXXX)" || fail "mktemp failed"
INSTALL_ROOT="$(mktemp -d /tmp/ngpfi-fresh-root.XXXXXX)" || fail "mktemp failed"
trap 'rm -rf "$STAGE" "$INSTALL_ROOT"' EXIT INT TERM

tar -xzf "$TGZ" -C "$STAGE" || fail "cannot extract $TGZ"
BIN="$STAGE/ngpfi-linux-amd64"
test -x "$BIN" || fail "extracted binary not executable: $BIN"
for f in installers/install-gateway.sh installers/install-edge.sh installers/install-mbn.sh installers/install-controller.sh config/examples/single-node.yaml config/examples/full-five-node.yaml SIGNING.md; do
  test -e "$STAGE/$f" || fail "bundle missing $f"
done
pass "release bundle is complete (binary + 4 installers + config + SIGNING.md)"

# --- install all four roles from the extracted tree ---
NGPFI_BIN="$BIN" "$STAGE/installers/install-gateway.sh" --root "$INSTALL_ROOT" --config "$STAGE/config/profiles/gateway.yaml" >"$STAGE/gw.log" 2>&1 || { cat "$STAGE/gw.log"; fail "install-gateway.sh from the bundle failed"; }
NGPFI_BIN="$BIN" "$STAGE/installers/install-edge.sh" --root "$INSTALL_ROOT" --config "$STAGE/config/profiles/edge.yaml" >"$STAGE/edge.log" 2>&1 || { cat "$STAGE/edge.log"; fail "install-edge.sh from the bundle failed"; }
NGPFI_BIN="$BIN" "$STAGE/installers/install-mbn.sh" --root "$INSTALL_ROOT" --config "$STAGE/config/profiles/mbn.yaml" >"$STAGE/mbn.log" 2>&1 || { cat "$STAGE/mbn.log"; fail "install-mbn.sh from the bundle failed"; }
NGPFI_BIN="$BIN" "$STAGE/installers/install-controller.sh" --root "$INSTALL_ROOT" --config "$STAGE/config/examples/full-five-node.yaml" >"$STAGE/ctrl.log" 2>&1 || { cat "$STAGE/ctrl.log"; fail "install-controller.sh from the bundle failed"; }
for f in etc/nftables.d/ngpfi.nft etc/hostapd/hostapd.conf etc/ngpfi/mbn-01/reticulum.conf var/lib/ngpfi/inventory/inventory.json etc/systemd/system/ngpfi-controller.service; do
  test -e "$INSTALL_ROOT/$f" || fail "fresh install missing $f"
done
pass "all 4 installers ran from the release bundle into a fresh root"

# --- smoke the extracted binary ---
STATE="$INSTALL_ROOT/var/lib/ngpfi"
"$BIN" version --json 2>/dev/null | grep -q "$VERSION" || fail "extracted binary does not report version $VERSION"
pass "extracted binary reports $VERSION"
"$BIN" validate "$STAGE/config/examples/single-node.yaml" >/dev/null 2>&1 || fail "validate of the bundled single-node config failed"
"$BIN" validate "$STAGE/config/examples/full-five-node.yaml" >/dev/null 2>&1 || fail "validate of the bundled full-five-node config failed"
pass "extracted binary validates the bundled configs"
"$BIN" render "$STAGE/config/examples/full-five-node.yaml" --out "$STAGE/out-a" >/dev/null 2>&1 || fail "render from the bundle failed"
"$BIN" render "$STAGE/config/examples/full-five-node.yaml" --out "$STAGE/out-b" >/dev/null 2>&1 || fail "second render from the bundle failed"
diff -r "$STAGE/out-a" "$STAGE/out-b" >/dev/null 2>&1 || fail "render from the bundle is not deterministic"
pass "extracted binary renders deterministically (byte-identical)"
"$BIN" --state-dir "$STATE" doctor >/tmp/ngpfi-fresh-doctor.log 2>&1
rc=$?
case "$rc" in 0|3|4) ;; *) fail "doctor exited $rc (want 0/3/4)" ;; esac
grep -q "ngpfi doctor" /tmp/ngpfi-fresh-doctor.log || fail "doctor printed no report header"
pass "doctor runs from the fresh install (exit $rc)"
"$BIN" --state-dir "$STATE" --config "$STAGE/config/examples/full-five-node.yaml" health --json >/tmp/ngpfi-fresh-health.log 2>&1
rc=$?
case "$rc" in 0|4) ;; *) fail "health exited $rc (want 0/4 on an unprovisioned fresh install)" ;; esac
pass "health runs from the fresh install (exit $rc)"

echo "FRESH-INSTALL PASS: release bundle installs all 4 roles into a clean root and the binary validates, renders, and doctors. (Clean-root smoke test — no full VM in this sandbox; see the test header.)"
