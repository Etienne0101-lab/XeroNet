# NGP-FI Makefile — Phase 5
# Targets: build | test | vet | install | release | sim | e2e | chaos | soak | fixtures | doctor | clean
# Go toolchain: expects `go` on PATH, or set GO=/path/to/go (see README).

GO      ?= go
BIN     ?= ngpfi
VERSION ?= 0.6.0-phase5
LDFLAGS := -s -w -X ngpfi/cli/internal/version.Version=$(VERSION)
GOFLAGS ?= -mod=vendor

.PHONY: build test vet install release sim e2e chaos soak clean fixtures doctor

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

# Cross-compile release artifacts (amd64 + arm64) + checksums.
# Signing: no signing key is generated or stored here. Release tarballs are
# checksummed (SHA-256); GPG/cosign signing is a manual step by the releaser
# holding the key (see docs/deployment-guide.md). Never commit a private key.
release: clean
	mkdir -p dist
	GOOS=linux GOARCH=amd64 $(GO) build $(GOFLAGS) -trimpath -ldflags "$(LDFLAGS)" -o dist/$(BIN)-linux-amd64 ./cli/cmd/ngpfi
	GOOS=linux GOARCH=arm64 $(GO) build $(GOFLAGS) -trimpath -ldflags "$(LDFLAGS)" -o dist/$(BIN)-linux-arm64 ./cli/cmd/ngpfi
	cp -r config dist/config
	cp README.md LICENSE CHANGELOG.md DECISIONS.md dist/
	tar -czf dist/$(BIN)-$(VERSION)-linux-amd64.tar.gz -C dist $(BIN)-linux-amd64 config README.md LICENSE CHANGELOG.md DECISIONS.md
	tar -czf dist/$(BIN)-$(VERSION)-linux-arm64.tar.gz -C dist $(BIN)-linux-arm64 config README.md LICENSE CHANGELOG.md DECISIONS.md
	cd dist && sha256sum $(BIN)-$(VERSION)-linux-*.tar.gz $(BIN)-linux-amd64 $(BIN)-linux-arm64 > SHA256SUMS
	@echo "release artifacts in dist/ (unsigned — see Makefile note)"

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
