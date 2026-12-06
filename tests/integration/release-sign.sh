#!/bin/sh
# NGP-FI integration test: release signing (Phase 6, ADR-035).
#
# Exercises `make release-sign` end to end with a THROWAWAY GPG key
# generated in a temporary GNUPGHOME (deleted afterwards). The key is
# labelled as a test key in its UID and must never sign a real
# release. Asserts:
#   1. `make release-sign` without GPG_KEYID exits 2 and prints the
#      releaser step (signing is never faked).
#   2. With a throwaway key, all three .asc signatures are created.
#   3. `gpg --verify` reports good signatures for all three.
#   4. No key material lands in the repo (GNUPGHOME is under /tmp).
#
# Usage: sh tests/integration/release-sign.sh [--root REPO]
# Exit 0: pass. Exit 1: fail.
set -u
ROOT="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
[ -n "${1:-}" ] && shift
GO="${GO:-$(command -v go || echo "$HOME/workspace/.tools/go/bin/go")}"
fail() { echo "FAIL: $1"; exit 1; }
pass() { echo "PASS: $1"; }

cd "$ROOT" || fail "cannot cd to $ROOT"
command -v gpg >/dev/null 2>&1 || fail "gpg not installed"

# Build the release artifacts first (unsigned).
GO="$GO" make release >/tmp/ngpfi-release-sign-build.log 2>&1 || { cat /tmp/ngpfi-release-sign-build.log; fail "make release failed"; }
test -f dist/SHA256SUMS || fail "dist/SHA256SUMS missing after make release"

# 1. No key configured: exit 2 + the releaser step, no signatures.
if GO="$GO" make release-sign >/tmp/ngpfi-release-sign-nokey.log 2>&1; then
  fail "make release-sign without GPG_KEYID must exit non-zero"
fi
grep -q "GPG_KEYID=<your key id>" /tmp/ngpfi-release-sign-nokey.log || fail "no-key run did not print the releaser step"
ls dist/*.asc >/dev/null 2>&1 && fail "signatures exist after the no-key run"
pass "make release-sign without GPG_KEYID exits 2 and prints the releaser step"

# 2. Throwaway key in a temp GNUPGHOME (never in the repo).
GNUPGHOME="$(mktemp -d /tmp/ngpfi-gpghome.XXXXXX)" || fail "mktemp failed"
export GNUPGHOME
chmod 700 "$GNUPGHOME"
trap 'rm -rf "$GNUPGHOME"' EXIT INT TERM
cat > "$GNUPGHOME/keyparams" <<'EOF'
%no-protection
Key-Type: eddsa
Key-Curve: ed25519
Name-Real: NGP-FI test key (DO NOT USE FOR RELEASES)
Name-Email: test-invalid@ngpfi.example
Expire-Date: 0
%commit
EOF
gpg --batch --gen-key "$GNUPGHOME/keyparams" >/dev/null 2>&1 || fail "throwaway key generation failed"
KEYID="$(gpg --batch --list-keys --with-colons test-invalid@ngpfi.example | awk -F: '$1=="pub"{print $5; exit}')"
[ -n "$KEYID" ] || fail "throwaway key id not found"
echo "throwaway key: $KEYID (GNUPGHOME $GNUPGHOME)"

GPG_KEYID="$KEYID" GNUPGHOME="$GNUPGHOME" GO="$GO" make release-sign >/tmp/ngpfi-release-sign.log 2>&1 || { cat /tmp/ngpfi-release-sign.log; fail "make release-sign with throwaway key failed"; }
for f in dist/SHA256SUMS.asc dist/ngpfi-*-linux-amd64.tar.gz.asc dist/ngpfi-*-linux-arm64.tar.gz.asc; do
  test -f "$f" || fail "missing signature: $f"
done
pass "release-sign created all three .asc signatures (throwaway key $KEYID)"

# 3. Every signature verifies.
AMD64_TGZ="$(echo dist/ngpfi-*-linux-amd64.tar.gz)"
ARM64_TGZ="$(echo dist/ngpfi-*-linux-arm64.tar.gz)"
gpg --batch --verify dist/SHA256SUMS.asc dist/SHA256SUMS >/dev/null 2>&1 || fail "SHA256SUMS.asc does not verify"
gpg --batch --verify "$AMD64_TGZ.asc" "$AMD64_TGZ" >/dev/null 2>&1 || fail "amd64 tarball signature does not verify"
gpg --batch --verify "$ARM64_TGZ.asc" "$ARM64_TGZ" >/dev/null 2>&1 || fail "arm64 tarball signature does not verify"
pass "all three signatures verify (gpg --verify good signature)"

# 4. No key material in the repo.
if grep -r "PRIVATE KEY" --include="*" . --exclude-dir=vendor --exclude-dir=.git --exclude-dir=dist --exclude-dir=bin 2>/dev/null | grep -v tests/integration/release-sign.sh; then
  fail "private key material found in the repo tree"
fi
case "$GNUPGHOME" in /tmp/*) pass "throwaway GNUPGHOME lives under /tmp (deleted by trap)" ;; *) fail "GNUPGHOME not under /tmp: $GNUPGHOME" ;; esac

echo "RELEASE-SIGN PASS: signing plumbing works end to end with a throwaway key; real releases need the releaser's own key (see SIGNING.md)."
