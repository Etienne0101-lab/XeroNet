# NGP-FI Makefile — Phase 0
# Targets: build | test | install | release | sim
# Go toolchain: expects `go` on PATH, or set GO=/path/to/go (see README).

GO      ?= go
BIN     ?= ngpfi
VERSION ?= 0.2.0-phase1
LDFLAGS := -s -w -X ngpfi/cli/internal/version.Version=$(VERSION)
GOFLAGS ?= -mod=vendor

.PHONY: build test vet install release sim e2e clean fixtures doctor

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
	python3 -c "import yaml,glob; [yaml.safe_load(open(f)) for f in glob.glob('sim/topology/*.yml')]; print('topologies: YAML OK')"
	if command -v dnsmasq >/dev/null 2>&1 && command -v dig >/dev/null 2>&1; then \
		sh tests/e2e/split-dns-and-uplink.sh; \
	else \
		echo "e2e: SKIPPED (dnsmasq/dig not installed on this host — run 'make e2e' where they exist)"; \
	fi

e2e: build
	sh tests/e2e/split-dns-and-uplink.sh

# Validate every bundled example + profile config.
fixtures: build
	for f in config/examples/*.yaml config/profiles/*.yaml; do ./bin/$(BIN) validate "$$f" || exit 1; done

doctor: build
	./bin/$(BIN) doctor

clean:
	rm -rf bin dist out
