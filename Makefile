# NGP-FI Makefile — Phase 6
# Targets: build | test | vet | install | release | release-sign | sim | e2e | chaos | soak | fixtures | doctor | clean
# Go toolchain: expects `go` on PATH, or set GO=/path/to/go (see README).
# Pinned toolchain: Go 1.27.4 (ADR-034 — govulncheck clean; 1.23.0 had
# 45 reachable stdlib vulns, 1.23.12 still had 37 fixed only in 1.24.9+).

GO      ?= go
BIN     ?= ngpfi
VERSION ?= 0.7.0-phase6
LDFLAGS := -s -w -X ngpfi/cli/internal/version.Version=$(VERSION)
GOFLAGS ?= -mod=vendor

.PHONY: build test vet install release release-sign sim e2e chaos soak clean fixtures doctor

build:
	$(GO) build $(GOFLAGS) -trimpath -ldflags "$(LDFLAGS)" -o bin/$(BIN) ./cli/cmd/ngpfi

test: build
	$(GO) vet $(GOFLAGS) ./...
	$(GO) test $(GOFLAGS) -count=1 ./...
	sh tests/integration/installers-idempotency.sh

# vet is part of `test`, kept as its own target for CI clarity.
vet:
	$(GO) vet $(GOFLAGS) ./...

install: build
	install -m 0755 bin/$(BIN) /usr/local/bin/$(BIN)

# Cross-compile release artifacts (amd64 + arm64) + checksums + the
# versioned installer bundle (installers/ + config + docs, so a fresh
# host installs from the tarball alone — see SIGNING.md).
# Signing: no signing key is generated or stored here. Release tarballs are
# checksummed (SHA-256); `make release-sign` signs them with the
# releaser's own GPG key (GPG_KEYID + GNUPGHOME), or prints the exact
# one-line releaser step when no key is configured. Never commit a
# private key.
release: clean
	mkdir -p dist
	GOOS=linux GOARCH=amd64 $(GO) build $(GOFLAGS) -trimpath -ldflags "$(LDFLAGS)" -o dist/$(BIN)-linux-amd64 ./cli/cmd/ngpfi
	GOOS=linux GOARCH=arm64 $(GO) build $(GOFLAGS) -trimpath -ldflags "$(LDFLAGS)" -o dist/$(BIN)-linux-arm64 ./cli/cmd/ngpfi
	cp -r config dist/config
	cp -r installers dist/installers
	cp README.md LICENSE CHANGELOG.md DECISIONS.md SIGNING.md dist/
	tar -czf dist/$(BIN)-$(VERSION)-linux-amd64.tar.gz -C dist $(BIN)-linux-amd64 config installers README.md LICENSE CHANGELOG.md DECISIONS.md SIGNING.md
	tar -czf dist/$(BIN)-$(VERSION)-linux-arm64.tar.gz -C dist $(BIN)-linux-arm64 config installers README.md LICENSE CHANGELOG.md DECISIONS.md SIGNING.md
	cd dist && sha256sum $(BIN)-$(VERSION)-linux-*.tar.gz $(BIN)-linux-amd64 $(BIN)-linux-arm64 > SHA256SUMS
	@echo "release artifacts in dist/ (unsigned — run 'make release-sign' with GPG_KEYID, see SIGNING.md)"

# Sign the release artifacts with the releaser's own GPG key.
# Requires: GPG_KEYID (the key id / fingerprint) and a GNUPGHOME
# holding the secret key (or gpg-agent). Signs SHA256SUMS and both
# tarballs (detached .asc signatures, verifiable with
# `gpg --verify`). With no GPG_KEYID set, prints the exact releaser
# step and exits 2 — signing is never faked with a generated key.
release-sign:
	@if [ -z "$(GPG_KEYID)" ]; then \
		echo "release-sign: no GPG_KEYID set."; \
		echo "Releaser step (one line): GPG_KEYID=<your key id> GNUPGHOME=<your gnupg home> make release-sign"; \
		echo "See SIGNING.md. Artifacts stay checksummed but unsigned."; \
		exit 2; \
	fi
	@test -f dist/SHA256SUMS || (echo "release-sign: run 'make release' first (no dist/SHA256SUMS)"; exit 1)
	gpg --batch --yes --detach-sign --armor --local-user "$(GPG_KEYID)" --output dist/SHA256SUMS.asc dist/SHA256SUMS
	gpg --batch --yes --detach-sign --armor --local-user "$(GPG_KEYID)" --output dist/$(BIN)-$(VERSION)-linux-amd64.tar.gz.asc dist/$(BIN)-$(VERSION)-linux-amd64.tar.gz
	gpg --batch --yes --detach-sign --armor --local-user "$(GPG_KEYID)" --output dist/$(BIN)-$(VERSION)-linux-arm64.tar.gz.asc dist/$(BIN)-$(VERSION)-linux-arm64.tar.gz
	@echo "signed: dist/SHA256SUMS.asc + both tarball .asc signatures (key $(GPG_KEYID))"

# Simulation harness self-tests (no radios, no Docker required).
# The e2e test needs dnsmasq + dig + a built binary; where they are
# absent `make sim` reports the skip plainly and stays green (CI has
# neither), while `make e2e` hard-requires them.
sim:
	python3 sim/uplink-fault-injector/fault-injector.py --self-test
	python3 sim/radio-emulator/emulator.py --self-test
	python3 sim/mesh-simulator/mesh_sim.py --self-test
	python3 sim/ha-simulator/keepalived_sim.py --self-test
	python3 -c "import yaml,glob; [yaml.safe_load(open(f)) for f in glob.glob('sim/topology/*.yml')]; print('topologies: YAML OK')"
	if command -v dnsmasq >/dev/null 2>&1 && command -v dig >/dev/null 2>&1; then \
		sh tests/e2e/split-dns-and-uplink.sh; \
	else \
		echo "e2e: SKIPPED (dnsmasq/dig not installed on this host — run 'make e2e' where they exist)"; \
	fi

# Chaos tests (Phase 2, Gate G2 a/b): full cascade + NYC Wi-Fi, driven
# by the real daemon against the real fault injector (~1 minute).
# Phase 3 (Gate G3 a/c/d): three-node BATMAN-adv mesh formation,
# mid-test node removal, HaLow radio-loss -> LoRa takeover, plus the
# gateway-HA promotion measurement.
# Phase 4 (Gate G4): DTN queue + flush on uplink-up, deadmesh
# activation policy (P4 only, drained on recovery), reboot survival
# (kill -9 with the queue intact).
# Phase 5 (Gate G5 a/c/d): 5-node controller provisioning (G5-a),
# alert fires on simulated gateway loss (G5-c, ~2 minutes: the 90 s
# AllUplinksDown `for` elapses in real time), VRRP standby promotion
# within the hard 10 s target on the rendered keepalived.conf (G5-d).
chaos: build
	python3 tests/chaos/uplink-cascade.py
	python3 tests/chaos/nyc-wifi.py
	python3 tests/chaos/mesh-chaos.py
	python3 tests/chaos/ha-promotion.py
	python3 tests/chaos/dtn-deadmesh.py
	python3 tests/chaos/dtn-reboot.py
	python3 tests/chaos/controller-five-node.py
	python3 tests/chaos/gateway-loss-alert.py

# 30-minute failover soak (Phase 2, Gate G2 c). Takes ~31 minutes wall
# clock; do not shorten it. Evidence lands in tests/chaos/soak-*.md.
soak: build
	python3 tests/chaos/soak.py

# The Reticulum handshake + adapter tests SKIP (exit 2, reported
# plainly, make stays green) when the RNS/Meshtastic venvs cannot be
# provisioned on this host — a skip is never dressed up as a pass, and
# the handshake is never faked. Where the venvs exist, both tests run
# for real (the handshake takes ~2-4 min on the LoRa floor profile).
e2e: build
	sh tests/e2e/split-dns-and-uplink.sh
	python3 tests/e2e/controller-api.py
	python3 tests/e2e/mesh-reticulum-handshake.py; rc=$$?; \
	if [ $$rc -eq 2 ]; then echo "handshake: SKIPPED (Reticulum venv unavailable — see the test output)"; \
	elif [ $$rc -ne 0 ]; then exit $$rc; fi
	python3 tests/e2e/mesh-adapter.py; rc=$$?; \
	if [ $$rc -eq 2 ]; then echo "adapter: SKIPPED (RNS/Meshtastic venv unavailable — see the test output)"; \
	elif [ $$rc -ne 0 ]; then exit $$rc; fi

# Validate every bundled example + profile config.
fixtures: build
	for f in config/examples/*.yaml config/profiles/*.yaml; do ./bin/$(BIN) validate "$$f" || exit 1; done

doctor: build
	./bin/$(BIN) doctor

clean:
	rm -rf bin dist out
