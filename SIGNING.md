# Signing NGP-FI releases

> **Status: Phase 6.** The signing mechanism is implemented and
> tested (`make release-sign`, `tests/integration/release-sign.sh`).
> No signing key is generated, stored, or shipped by this repo —
> the release signer is always the releaser, with their own key.

## What `make release` produces

- `dist/ngpfi-0.7.0-phase6-linux-amd64.tar.gz` — amd64 binary +
  `config/` + `installers/` + README/LICENSE/CHANGELOG/DECISIONS/SIGNING
- `dist/ngpfi-0.7.0-phase6-linux-arm64.tar.gz` — same for arm64
- `dist/ngpfi-linux-amd64`, `dist/ngpfi-linux-arm64` — bare binaries
- `dist/SHA256SUMS` — SHA-256 of the four files above

These are **checksummed but unsigned** until the releaser signs them.

## Releaser step (one line)

```sh
GPG_KEYID=<your key id or fingerprint> GNUPGHOME=<your gnupg home> make release-sign
```

That creates, next to each artifact:

- `dist/SHA256SUMS.asc` — detached signature over the checksums
- `dist/ngpfi-<version>-linux-amd64.tar.gz.asc`
- `dist/ngpfi-<version>-linux-arm64.tar.gz.asc`

`make release-sign` with no `GPG_KEYID` set prints this step and
exits 2 — signing is never faked, and no key is ever generated for
the releaser. Bring your own GPG key (or a hardware key via
gpg-agent); `GNUPGHOME` must hold the secret key, or gpg-agent must
already have it unlocked.

## Verifying a release (anyone)

```sh
sha256sum -c dist/SHA256SUMS
gpg --verify dist/SHA256SUMS.asc dist/SHA256SUMS
gpg --verify dist/ngpfi-<version>-linux-amd64.tar.gz.asc
gpg --verify dist/ngpfi-<version>-linux-arm64.tar.gz.asc
```

`gpg --verify` must report a **good signature** from the expected
releaser key. A release whose checksums verify but whose signatures
do not (or are absent) is **not a signed release** — treat it as
untrusted until the releaser signs it.

## Test keys

`tests/integration/release-sign.sh` exercises the whole flow with a
throwaway GPG key generated in a temporary `GNUPGHOME` under
`/tmp` (deleted afterwards). A test key is labelled as such in its
UID and is **never** shipped, committed, or used to sign a real
release. If you see a signature from `NGP-FI test key (DO NOT USE
FOR RELEASES)`, it came from the test — not from a release.
