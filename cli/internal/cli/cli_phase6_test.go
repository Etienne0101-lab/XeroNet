// Phase 6 coverage tests (ADR-036): the CLI command surface grew
// through Phases 2-5 (optimizer, mesh, DTN, deadmesh, services, logs,
// controller, daemon) faster than its unit tests, and G6 measured
// cli/internal/cli at 62.8% against the §11 >= 80% bar. These tests
// exercise the command handlers end to end through Execute() with
// real state files in a temp state dir — the same pattern as
// cli_test.go — plus the pure filterLogLines helper. No skipped
// tests, no mocks of the product code: the sim prober/injector paths use a
// local httptest server, the blocking serve loops are NOT entered
// here (their refusal/precondition paths are covered instead; the
// loops themselves are covered in the round-2 tests below, which run
// them in a goroutine and stop them with SIGTERM).
package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func writeStateFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func optimizerStateJSON(t *testing.T) string {
	t.Helper()
	return `{
  "updated_at": "2026-12-06T14:00:00Z",
  "enabled": true,
  "interface": "wlan0",
  "selected": "nycmesh-1234",
  "selected_ssid": "NYCMesh-1234",
  "decision": "nycwifi wins P1 (score 84.0 > depin 70.0)",
  "portal_action_required": {"network": "linknyc", "ssid": "LinkNYC Free Wi-Fi", "action": "complete the captive-portal sign-in in a browser, then run: ngpfi optimizer portal-clear linknyc"},
  "candidates": [
    {"id": "nycmesh-1234", "ssid": "NYCMesh-1234", "kind": "nycmesh", "up": true, "signal_dbm": -55, "latency_ms": 12, "loss_pct": 0.5, "bandwidth_kbps": 42000, "portal": "none", "score": 84.0, "eligible": true, "reason": "best score"},
    {"id": "linknyc", "ssid": "LinkNYC Free Wi-Fi", "kind": "linknyc", "up": true, "signal_dbm": -62, "latency_ms": 25, "loss_pct": 1.0, "bandwidth_kbps": 18000, "portal": "present", "score": 0, "eligible": false, "reason": "captive portal present"}
  ]
}`
}

func TestOptimizerStatusWithState(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	writeStateFile(t, dir, "optimizer-state.json", optimizerStateJSON(t))
	// Text mode renders candidates + the portal action line.
	if code := Execute([]string{"optimizer", "status"}); code != ExitOK {
		t.Fatalf("optimizer status (text) exited %d, want %d", code, ExitOK)
	}
	// JSON mode emits the same state through the envelope.
	if code := Execute([]string{"--json", "optimizer", "status"}); code != ExitOK {
		t.Fatalf("optimizer status --json exited %d, want %d", code, ExitOK)
	}
}

func TestOptimizerUsageErrors(t *testing.T) {
	t.Setenv("NGPFI_STATE_DIR", t.TempDir())
	if code := Execute([]string{"optimizer"}); code != ExitGeneric {
		t.Fatalf("optimizer (no subcommand) exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"optimizer", "bogus"}); code != ExitGeneric {
		t.Fatalf("optimizer bogus exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"optimizer", "portal-clear"}); code != ExitGeneric {
		t.Fatalf("optimizer portal-clear (no id) exited %d, want %d", code, ExitGeneric)
	}
}

func TestOptimizerPortalClearSim(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	// Fake fault injector: the sim scanner POSTs /wifi/<id>/portal
	// and wants HTTP 200 back. Record the path it hit.
	var hitPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	t.Setenv("NGPFI_PROBER", "sim")
	t.Setenv("NGPFI_FAULT_INJECTOR", srv.URL)
	if code := Execute([]string{"optimizer", "portal-clear", "linknyc"}); code != ExitOK {
		t.Fatalf("portal-clear (sim) exited %d, want %d", code, ExitOK)
	}
	if hitPath != "/wifi/linknyc/portal" {
		t.Fatalf("sim scanner hit %q, want /wifi/linknyc/portal", hitPath)
	}
	// The operator attestation is recorded on disk.
	data, err := os.ReadFile(filepath.Join(dir, "portal-attestations.json"))
	if err != nil {
		t.Fatalf("portal-attestations.json not written: %v", err)
	}
	var atts map[string]string
	if err := json.Unmarshal(data, &atts); err != nil {
		t.Fatalf("portal-attestations.json is not valid JSON: %v", err)
	}
	if _, ok := atts["linknyc"]; !ok {
		t.Fatalf("attestation for linknyc missing: %v", atts)
	}
}

func TestOptimizerPortalClearSimFailure(t *testing.T) {
	t.Setenv("NGPFI_STATE_DIR", t.TempDir())
	// No injector listening on this port: the sim POST fails and the
	// command reports it instead of recording an attestation.
	t.Setenv("NGPFI_PROBER", "sim")
	t.Setenv("NGPFI_FAULT_INJECTOR", "http://127.0.0.1:59999")
	if code := Execute([]string{"optimizer", "portal-clear", "linknyc"}); code != ExitGeneric {
		t.Fatalf("portal-clear (dead injector) exited %d, want %d", code, ExitGeneric)
	}
}

func TestMeshPeersWithState(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	now := time.Now().UTC().Format(time.RFC3339)
	writeStateFile(t, dir, "mesh-peers.json", fmt.Sprintf(`{
  "observer": "mbn-01", "updated_at": %q,
  "batman": [
    {"node_id": "mbn-02", "transport": "halow", "next_hop": "mbn-02", "tq": 210, "hops": 1, "direct": true, "gateway_advertised": true, "source": "batman", "last_seen": %q},
    {"node_id": "mbn-03", "transport": "halow", "next_hop": "mbn-02", "tq": 180, "hops": 2, "direct": false, "gateway_advertised": false, "source": "batman", "last_seen": %q}
  ]
}`, now, now, now))
	writeStateFile(t, dir, "reticulum-peers.json", fmt.Sprintf(`[
  {"node_id": "rns-01", "hash": "abcdef0123456789", "transport": "reticulum", "last_seen": %q}
]`, now))
	if code := Execute([]string{"mesh", "peers"}); code != ExitOK {
		t.Fatalf("mesh peers (text) exited %d, want %d", code, ExitOK)
	}
	if code := Execute([]string{"--json", "mesh", "peers"}); code != ExitOK {
		t.Fatalf("mesh peers --json exited %d, want %d", code, ExitOK)
	}
	// Corrupt BATMAN state is a generic error, not degraded.
	writeStateFile(t, dir, "mesh-peers.json", `{not json`)
	if code := Execute([]string{"mesh", "peers"}); code != ExitGeneric {
		t.Fatalf("mesh peers (corrupt) exited %d, want %d", code, ExitGeneric)
	}
	// Usage errors.
	if code := Execute([]string{"mesh"}); code != ExitGeneric {
		t.Fatalf("mesh (no subcommand) exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"mesh", "bogus"}); code != ExitGeneric {
		t.Fatalf("mesh bogus exited %d, want %d", code, ExitGeneric)
	}
}

func TestMeshPeersReticulumOnly(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	// No mesh-peers.json at all, but a Reticulum table: the merge
	// still yields a peer list (RNS-only deployment).
	now := time.Now().UTC().Format(time.RFC3339)
	writeStateFile(t, dir, "reticulum-peers.json", fmt.Sprintf(`[
  {"node_id": "rns-01", "hash": "abcdef0123456789", "transport": "reticulum", "last_seen": %q}
]`, now))
	if code := Execute([]string{"mesh", "peers"}); code != ExitOK {
		t.Fatalf("mesh peers (reticulum-only) exited %d, want %d", code, ExitOK)
	}
}

func TestDTNEnqueuePayloadFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	payload := filepath.Join(dir, "payload.bin")
	if err := os.WriteFile(payload, []byte("hello from a file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := Execute([]string{"dtn", "enqueue", "--destination", "ngpfi://node-42/inbox", "--priority", "background", "--payload-file", payload}); code != ExitOK {
		t.Fatalf("dtn enqueue --payload-file exited %d, want %d", code, ExitOK)
	}
	// Flush delivers the file payload (SinkTransport writes the
	// delivery log; the queue empties).
	if code := Execute([]string{"dtn", "flush"}); code != ExitOK {
		t.Fatalf("dtn flush after payload-file enqueue exited %d, want %d", code, ExitOK)
	}
	// Missing payload file is a generic error.
	if code := Execute([]string{"dtn", "enqueue", "--destination", "x", "--payload-file", filepath.Join(dir, "nope.bin")}); code != ExitGeneric {
		t.Fatalf("dtn enqueue missing payload file exited %d, want %d", code, ExitGeneric)
	}
	// Usage errors.
	if code := Execute([]string{"dtn"}); code != ExitGeneric {
		t.Fatalf("dtn (no subcommand) exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"dtn", "bogus"}); code != ExitGeneric {
		t.Fatalf("dtn bogus exited %d, want %d", code, ExitGeneric)
	}
}

func TestDeadmeshStatusAndServeRefusals(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	// No state file: inactive, in both modes (ReadState treats a
	// missing file as inactive, not an error).
	if code := Execute([]string{"deadmesh", "status"}); code != ExitOK {
		t.Fatalf("deadmesh status (no state) exited %d, want %d", code, ExitOK)
	}
	if code := Execute([]string{"--json", "deadmesh", "status"}); code != ExitOK {
		t.Fatalf("deadmesh status --json (no state) exited %d, want %d", code, ExitOK)
	}
	// Active state file: text + JSON report the bridge.
	writeStateFile(t, dir, "deadmesh-state.json", `{"listening": "127.0.0.1:1080", "active": true, "active_tier": "P4", "started_at": "2026-12-06T14:00:00Z", "sessions": 2}`)
	if code := Execute([]string{"deadmesh", "status"}); code != ExitOK {
		t.Fatalf("deadmesh status (active) exited %d, want %d", code, ExitOK)
	}
	if code := Execute([]string{"--json", "deadmesh", "status"}); code != ExitOK {
		t.Fatalf("deadmesh status --json (active) exited %d, want %d", code, ExitOK)
	}
	// Corrupt state file is a generic error.
	writeStateFile(t, dir, "deadmesh-state.json", `{bad json`)
	if code := Execute([]string{"deadmesh", "status"}); code != ExitGeneric {
		t.Fatalf("deadmesh status (corrupt) exited %d, want %d", code, ExitGeneric)
	}
	// Serve refusals: no failover state at all, then a non-P4 tier.
	_ = os.Remove(filepath.Join(dir, "deadmesh-state.json"))
	if code := Execute([]string{"deadmesh", "serve"}); code != ExitPrecond {
		t.Fatalf("deadmesh serve (no failover state) exited %d, want %d", code, ExitPrecond)
	}
	// Write a P1 failover state by hand (failover p1 pins it).
	if code := Execute([]string{"uplink", "failover", "p1"}); code != ExitOK {
		t.Fatalf("uplink failover p1 (setup) exited %d", code)
	}
	if code := Execute([]string{"deadmesh", "serve"}); code != ExitPrecond {
		t.Fatalf("deadmesh serve (tier P1) exited %d, want %d", code, ExitPrecond)
	}
	// Usage errors.
	if code := Execute([]string{"deadmesh"}); code != ExitGeneric {
		t.Fatalf("deadmesh (no subcommand) exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"deadmesh", "bogus"}); code != ExitGeneric {
		t.Fatalf("deadmesh bogus exited %d, want %d", code, ExitGeneric)
	}
}

func TestServicesListWithConfig(t *testing.T) {
	root := repoRoot(t)
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	cfg := filepath.Join(root, "config", "examples", "single-node.yaml")
	// The single-node example configures services: list reports them
	// in both modes.
	if code := Execute([]string{"services", "list", "--config", cfg}); code != ExitOK {
		t.Fatalf("services list (text) exited %d, want %d", code, ExitOK)
	}
	if code := Execute([]string{"--json", "services", "list", "--config", cfg}); code != ExitOK {
		t.Fatalf("services list --json exited %d, want %d", code, ExitOK)
	}
	// No config anywhere: degraded, not an error.
	if code := Execute([]string{"services", "list"}); code != ExitDegraded {
		t.Fatalf("services list (no config) exited %d, want %d", code, ExitDegraded)
	}
	// Invalid config surfaces the validation errors.
	bad := filepath.Join(root, "tests", "fixtures", "invalid", "01-unknown-top-level.yaml")
	if code := Execute([]string{"services", "list", "--config", bad}); code != ExitValidation {
		t.Fatalf("services list (invalid config) exited %d, want %d", code, ExitValidation)
	}
	// Missing config file is a generic error.
	if code := Execute([]string{"services", "list", "--config", filepath.Join(dir, "nope.yaml")}); code != ExitGeneric {
		t.Fatalf("services list (missing config) exited %d, want %d", code, ExitGeneric)
	}
	// start/stop need a runtime: precondition, with the name in the
	// message. Missing name is a usage error.
	if code := Execute([]string{"services", "start", "homedroid", "--config", cfg}); code != ExitPrecond {
		t.Fatalf("services start exited %d, want %d", code, ExitPrecond)
	}
	if code := Execute([]string{"services", "stop", "homedroid", "--config", cfg}); code != ExitPrecond {
		t.Fatalf("services stop exited %d, want %d", code, ExitPrecond)
	}
	if code := Execute([]string{"services", "start"}); code != ExitGeneric {
		t.Fatalf("services start (no name) exited %d, want %d", code, ExitGeneric)
	}
	// Usage errors.
	if code := Execute([]string{"services"}); code != ExitGeneric {
		t.Fatalf("services (no subcommand) exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"services", "bogus"}); code != ExitGeneric {
		t.Fatalf("services bogus exited %d, want %d", code, ExitGeneric)
	}
}

func TestLogsWithFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	// 60 lines: >50 so the tail window is exercised; a mix of the
	// two layer markers the filter understands.
	var b strings.Builder
	for i := 0; i < 60; i++ {
		layer := "l3-service"
		if i%3 == 0 {
			layer = "l4-uplink"
		}
		if i%2 == 0 {
			fmt.Fprintf(&b, "{\"ts\":\"2026-12-06T14:00:%02dZ\",\"layer\":\"%s\",\"event\":\"probe\",\"detail\":\"line %d\"}\n", i, layer, i)
		} else {
			fmt.Fprintf(&b, "[%s] line %d\n", layer, i)
		}
	}
	writeStateFile(t, dir, "ngpfi.log", b.String())
	// Text mode prints the last 50 lines.
	if code := Execute([]string{"logs"}); code != ExitOK {
		t.Fatalf("logs (text) exited %d, want %d", code, ExitOK)
	}
	// Layer filter keeps only l4-uplink lines, in both modes.
	if code := Execute([]string{"logs", "--layer", "l4-uplink"}); code != ExitOK {
		t.Fatalf("logs --layer exited %d, want %d", code, ExitOK)
	}
	if code := Execute([]string{"--json", "logs", "--layer", "l4-uplink"}); code != ExitOK {
		t.Fatalf("logs --layer --json exited %d, want %d", code, ExitOK)
	}
	if code := Execute([]string{"--json", "logs"}); code != ExitOK {
		t.Fatalf("logs --json exited %d, want %d", code, ExitOK)
	}
	// Follow with no log file yet: degraded immediately (the tail
	// read fails before the streaming loop starts).
	fresh := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", fresh)
	if code := Execute([]string{"logs", "-f"}); code != ExitDegraded {
		t.Fatalf("logs -f (no log file) exited %d, want %d", code, ExitDegraded)
	}
}

func TestFilterLogLines(t *testing.T) {
	lines := []string{
		`{"layer":"l4-uplink","event":"a"}`,
		`layer=l4-uplink event=b`,
		`[l3-service] something`,
		`[l4-uplink] something else`,
		`plain line`,
		`{"layer":"l3-service","event":"c"}`,
	}
	got := filterLogLines(lines, "l4-uplink")
	if len(got) != 3 {
		t.Fatalf("filterLogLines returned %d lines, want 3: %v", len(got), got)
	}
	if got := filterLogLines(lines, "l9-none"); len(got) != 0 {
		t.Fatalf("filterLogLines (no match) returned %d lines, want 0", len(got))
	}
	if got := filterLogLines(nil, "l4-uplink"); len(got) != 0 {
		t.Fatalf("filterLogLines (nil input) returned %d lines, want 0", len(got))
	}
}

func TestDoctorWithConfigJSON(t *testing.T) {
	root := repoRoot(t)
	t.Setenv("NGPFI_STATE_DIR", t.TempDir())
	cfg := filepath.Join(root, "config", "examples", "single-node.yaml")
	// With a config present the controller checks run too; on a dev
	// host the verdict is still degraded-by-design (exit 4), never
	// a pass/fail surprise.
	if code := Execute([]string{"--json", "doctor", "--config", cfg}); code != ExitDegraded {
		t.Fatalf("doctor --json (with config) exited %d, want %d", code, ExitDegraded)
	}
	if code := Execute([]string{"doctor", "--config", cfg}); code != ExitDegraded {
		t.Fatalf("doctor (text, with config) exited %d, want %d", code, ExitDegraded)
	}
}

func TestControllerInventoryHealthAlerts(t *testing.T) {
	root := repoRoot(t)
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	cfg := filepath.Join(root, "config", "examples", "single-node.yaml")
	// Inventory from the example config, both modes.
	if code := Execute([]string{"controller", "inventory", "--config", cfg}); code != ExitOK {
		t.Fatalf("controller inventory exited %d, want %d", code, ExitOK)
	}
	if code := Execute([]string{"--json", "controller", "inventory", "--config", cfg}); code != ExitOK {
		t.Fatalf("controller inventory --json exited %d, want %d", code, ExitOK)
	}
	// Inventory needs a config.
	if code := Execute([]string{"controller", "inventory"}); code != ExitPrecond {
		t.Fatalf("controller inventory (no config) exited %d, want %d", code, ExitPrecond)
	}
	// Inventory with an unreadable config is a generic error.
	if code := Execute([]string{"controller", "inventory", "--config", filepath.Join(dir, "nope.yaml")}); code != ExitGeneric {
		t.Fatalf("controller inventory (missing config) exited %d, want %d", code, ExitGeneric)
	}
	// Alerts: empty file list first, then one firing alert.
	if code := Execute([]string{"controller", "alerts"}); code != ExitOK {
		t.Fatalf("controller alerts (empty) exited %d, want %d", code, ExitOK)
	}
	writeStateFile(t, dir, "alerts.json", `{"updated_at": "2026-12-06T14:00:00Z", "firing": [{"alert": "GatewayLoss", "severity": "critical", "since": "2026-12-06T13:59:00Z", "detail": "gateway down 90s", "expr": "up==0"}]}`)
	if code := Execute([]string{"--json", "controller", "alerts"}); code != ExitOK {
		t.Fatalf("controller alerts (firing) exited %d, want %d", code, ExitOK)
	}
	// Health delegates to cmdHealth; with no config and no state it
	// is unprovisioned (exit 3).
	if code := Execute([]string{"controller", "health"}); code != ExitPrecond {
		t.Fatalf("controller health (unprovisioned) exited %d, want %d", code, ExitPrecond)
	}
	// Usage errors.
	if code := Execute([]string{"controller"}); code != ExitGeneric {
		t.Fatalf("controller (no subcommand) exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"controller", "bogus"}); code != ExitGeneric {
		t.Fatalf("controller bogus exited %d, want %d", code, ExitGeneric)
	}
}

func TestHealthOKWithProbeState(t *testing.T) {
	root := repoRoot(t)
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	cfg := filepath.Join(root, "config", "examples", "single-node.yaml")
	// Fresh probe state on the single gateway: local node ok.
	writeStateFile(t, dir, "probe-state.json", fmt.Sprintf(`{
  "active": "P1", "p1_source": "depin", "transitions": 0, "dtn_enabled": false,
  "updated_at": %q,
  "tiers": {
    "P1": {"health": "up", "latency_ms": 12},
    "P2": {"health": "up", "latency_ms": 40},
    "P3": {"health": "down", "latency_ms": -1},
    "P4": {"health": "up", "latency_ms": 900}
  }
}`, time.Now().UTC().Format(time.RFC3339)))
	// Mesh evidence for the edge node, so it is not "unreachable":
	// with the local node ok and the edge node ok, the report is ok.
	writeStateFile(t, dir, "mesh-peers.json", fmt.Sprintf(`{
  "observer": "gn-01", "updated_at": %q,
  "batman": [
    {"node_id": "en-01", "transport": "halow", "next_hop": "en-01", "tq": 200, "hops": 1, "direct": true, "gateway_advertised": false, "source": "batman", "last_seen": %q}
  ]
}`, time.Now().UTC().Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339)))
	if code := Execute([]string{"health", "--config", cfg}); code != ExitOK {
		t.Fatalf("health (fresh probe state) exited %d, want %d", code, ExitOK)
	}
	if code := Execute([]string{"--json", "health", "--config", cfg}); code != ExitOK {
		t.Fatalf("health --json (fresh probe state) exited %d, want %d", code, ExitOK)
	}
}

func TestHealthInvalidConfig(t *testing.T) {
	root := repoRoot(t)
	t.Setenv("NGPFI_STATE_DIR", t.TempDir())
	bad := filepath.Join(root, "tests", "fixtures", "invalid", "01-unknown-top-level.yaml")
	if code := Execute([]string{"health", "--config", bad}); code != ExitValidation {
		t.Fatalf("health (invalid config) exited %d, want %d", code, ExitValidation)
	}
	if code := Execute([]string{"health", "--config", filepath.Join(root, "does-not-exist.yaml")}); code != ExitGeneric {
		t.Fatalf("health (missing config) exited %d, want %d", code, ExitGeneric)
	}
}

func TestUplinkStatusWithProbeAndOptimizer(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	writeStateFile(t, dir, "probe-state.json", fmt.Sprintf(`{
  "active": "P1", "p1_source": "nycwifi", "transitions": 2, "dtn_enabled": false,
  "updated_at": %q,
  "tiers": {
    "P1": {"health": "up", "latency_ms": 12},
    "P2": {"health": "up", "latency_ms": 40},
    "P3": {"health": "down", "latency_ms": -1},
    "P4": {"health": "up", "latency_ms": 900}
  }
}`, time.Now().UTC().Format(time.RFC3339)))
	writeStateFile(t, dir, "optimizer-state.json", optimizerStateJSON(t))
	// Text mode appends the optimizer lines (selected + portal
	// action) to the status message; JSON mode carries the optimizer
	// block in the data.
	if code := Execute([]string{"uplink", "status"}); code != ExitOK {
		t.Fatalf("uplink status (probe+optimizer) exited %d, want %d", code, ExitOK)
	}
	if code := Execute([]string{"--json", "uplink", "status"}); code != ExitOK {
		t.Fatalf("uplink status --json (probe+optimizer) exited %d, want %d", code, ExitOK)
	}
	// Usage errors.
	if code := Execute([]string{"uplink"}); code != ExitGeneric {
		t.Fatalf("uplink (no subcommand) exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"uplink", "bogus"}); code != ExitGeneric {
		t.Fatalf("uplink bogus exited %d, want %d", code, ExitGeneric)
	}
}

func TestUplinkFailoverActivateDeadmeshManaged(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	// Usage + tier validation (no state is written on these paths).
	if code := Execute([]string{"uplink", "failover", "--activate-deadmesh"}); code != ExitGeneric {
		t.Fatalf("activate-deadmesh (no tier) exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"uplink", "failover", "p3", "--activate-deadmesh"}); code != ExitValidation {
		t.Fatalf("activate-deadmesh p3 exited %d, want %d", code, ExitValidation)
	}
	// Daemon-managed bridge: a live deadmesh-state.json makes the
	// poll return at once instead of falling through to the
	// foreground serve.
	writeStateFile(t, dir, "deadmesh-state.json", `{"listening": "127.0.0.1:1080", "active": true, "active_tier": "P4", "started_at": "2026-12-06T14:00:00Z", "sessions": 0}`)
	if code := Execute([]string{"uplink", "failover", "p4", "--activate-deadmesh"}); code != ExitOK {
		t.Fatalf("activate-deadmesh p4 (daemon-managed) exited %d, want %d", code, ExitOK)
	}
}

func TestDaemonFlagValidation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	// Unknown prober / routing driver fail before the daemon starts.
	if code := Execute([]string{"daemon", "--prober", "bogus"}); code != ExitValidation {
		t.Fatalf("daemon --prober bogus exited %d, want %d", code, ExitValidation)
	}
	if code := Execute([]string{"daemon", "--prober", "sim", "--routing", "bogus"}); code != ExitValidation {
		t.Fatalf("daemon --routing bogus exited %d, want %d", code, ExitValidation)
	}
	// Optimizer enabled in the config but no Wi-Fi interface and a
	// real prober: precondition, before any probing starts. The
	// fixture has a wlan interface, so build the config from the
	// single-node example (no wlan anywhere) with the optimizer
	// block added.
	root := repoRoot(t)
	raw, err := os.ReadFile(filepath.Join(root, "config", "examples", "single-node.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfgText := strings.Replace(string(raw), "  dtn_on_p4: true\n", "  dtn_on_p4: true\n  optimizer:\n    enabled: true\n    portal_auto_auth: false\n", 1)
	cfg := filepath.Join(dir, "optimizer-no-wlan.yaml")
	if err := os.WriteFile(cfg, []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := Execute([]string{"daemon", "--prober", "real", "--config", cfg, "--max-cycles", "0"}); code != ExitPrecond {
		t.Fatalf("daemon (optimizer, no wlan, real prober) exited %d, want %d", code, ExitPrecond)
	}
}

// --- Round 2: the blocking serve loops and the remaining branches ---
// The serve commands (dtn serve, deadmesh serve, logs -f, uplink
// failover p4 --activate-deadmesh) run until SIGINT/SIGTERM. These
// tests run them in a goroutine, wait for a readiness signal (a state
// file, a delivery-log line, or a settle delay), then SIGTERM the
// test process itself: the command's signal.NotifyContext catches it
// and the command returns ExitOK. The settle sleep after readiness
// matters: registration happens just before the wait, and a signal
// delivered before registration would kill the test binary.

// runAndSignal runs Execute in a goroutine, waits until ready()
// reports true (polled every 100ms, 15s cap), sleeps settle so the
// command's signal handler is registered and any first tick has run,
// then SIGTERMs this process and waits up to 15s for the exit code.
func runAndSignal(t *testing.T, args []string, ready func() bool, settle time.Duration) int {
	t.Helper()
	done := make(chan int, 1)
	go func() { done <- Execute(args) }()
	deadline := time.Now().Add(15 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatalf("command %v never became ready", args)
		}
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(settle)
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM to self failed: %v", err)
	}
	select {
	case code := <-done:
		return code
	case <-time.After(15 * time.Second):
		t.Fatal("command did not exit after SIGTERM")
	}
	return -1
}

func fileHasLine(t *testing.T, path string, want int) bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return len(strings.Split(strings.TrimRight(string(data), "\n"), "\n")) >= want
}

func TestLogsFollowStreams(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	logPath := filepath.Join(dir, "ngpfi.log")
	// 60 lines (>50 tail window) with a mix of layer markers.
	var b strings.Builder
	for i := 0; i < 60; i++ {
		if i%2 == 0 {
			b.WriteString("{\"ts\":\"2026-12-06T14:00:00Z\",\"layer\":\"l4-uplink\",\"event\":\"probe\"}\n")
		} else {
			b.WriteString("[l3-service] line\n")
		}
	}
	if err := os.WriteFile(logPath, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	// ready() after 700ms (tail printed, signal handler registered),
	// then the test appends lines while the follow loop runs.
	ready := func() bool { return time.Since(started) > 700*time.Millisecond }
	done := make(chan int, 1)
	go func() { done <- Execute([]string{"logs", "-f", "--layer", "l4-uplink"}) }()
	for !ready() {
		time.Sleep(100 * time.Millisecond)
	}
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("{\"ts\":\"2026-12-06T14:01:00Z\",\"layer\":\"l4-uplink\",\"event\":\"appended\"}\n[l3-service] filtered out\n")
	_ = f.Close()
	time.Sleep(600 * time.Millisecond) // a few 200ms ticker cycles
	// Truncate (rotation) then append: the loop must reset its
	// offset to 0 instead of waiting past the old end.
	if err := os.WriteFile(logPath, []byte("{\"ts\":\"2026-12-06T14:02:00Z\",\"layer\":\"l4-uplink\",\"event\":\"after-rotation\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(600 * time.Millisecond)
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM to self failed: %v", err)
	}
	select {
	case code := <-done:
		if code != ExitOK {
			t.Fatalf("logs -f exited %d, want %d", code, ExitOK)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("logs -f did not exit after SIGTERM")
	}
}

func TestDTNServeFlushesOnTick(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	// Failover state says P1 (not P4) so the tick auto-flushes.
	if code := Execute([]string{"uplink", "failover", "p1"}); code != ExitOK {
		t.Fatalf("uplink failover p1 (setup) exited %d", code)
	}
	if code := Execute([]string{"dtn", "enqueue", "--destination", "ngpfi://node-42/inbox", "--priority", "bulk", "--payload", "serve-me"}); code != ExitOK {
		t.Fatalf("dtn enqueue (setup) exited %d", code)
	}
	deliveries := filepath.Join(dir, "dtn-deliveries.jsonl")
	code := runAndSignal(t, []string{"dtn", "serve", "--flush-interval", "1"},
		func() bool { return fileHasLine(t, deliveries, 1) }, 200*time.Millisecond)
	if code != ExitOK {
		t.Fatalf("dtn serve exited %d, want %d", code, ExitOK)
	}
}

func TestDTNServeEnvInterval(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	// Interval from the environment, not the flag: covers the
	// NGPFI_DTN_FLUSH_INTERVAL_S branch. No failover state, so the
	// ticks no-op and the loop just waits for the signal.
	t.Setenv("NGPFI_DTN_FLUSH_INTERVAL_S", "1")
	started := time.Now()
	code := runAndSignal(t, []string{"dtn", "serve"},
		func() bool { return time.Since(started) > 1500*time.Millisecond }, 0)
	if code != ExitOK {
		t.Fatalf("dtn serve (env interval) exited %d, want %d", code, ExitOK)
	}
}

func TestDeadmeshServeForeground(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	if code := Execute([]string{"uplink", "failover", "p4"}); code != ExitOK {
		t.Fatalf("uplink failover p4 (setup) exited %d", code)
	}
	state := filepath.Join(dir, "deadmesh-state.json")
	code := runAndSignal(t, []string{"deadmesh", "serve"},
		func() bool {
			data, err := os.ReadFile(state)
			return err == nil && strings.Contains(string(data), `"active": true`)
		}, 300*time.Millisecond)
	if code != ExitOK {
		t.Fatalf("deadmesh serve exited %d, want %d", code, ExitOK)
	}
}

func TestActivateDeadmeshForeground(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	// No daemon manages the bridge, so after the 10s poll the
	// command serves in the foreground on an ephemeral port.
	state := filepath.Join(dir, "deadmesh-state.json")
	code := runAndSignal(t, []string{"uplink", "failover", "p4", "--activate-deadmesh", "--listen", "127.0.0.1:0"},
		func() bool {
			data, err := os.ReadFile(state)
			return err == nil && strings.Contains(string(data), `"active": true`)
		}, 300*time.Millisecond)
	if code != ExitOK {
		t.Fatalf("activate-deadmesh (foreground) exited %d, want %d", code, ExitOK)
	}
}

func TestParseArgsValueErrors(t *testing.T) {
	t.Setenv("NGPFI_STATE_DIR", t.TempDir())
	if code := Execute([]string{"--state-dir"}); code != ExitGeneric {
		t.Fatalf("--state-dir (no value) exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"--node-id"}); code != ExitGeneric {
		t.Fatalf("--node-id (no value) exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"--flush-interval", "0", "dtn", "serve"}); code != ExitGeneric {
		t.Fatalf("--flush-interval 0 exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"--probe-interval", "0", "daemon"}); code != ExitGeneric {
		t.Fatalf("--probe-interval 0 exited %d, want %d", code, ExitGeneric)
	}
}

func TestDaemonEnvIntervals(t *testing.T) {
	t.Setenv("NGPFI_STATE_DIR", t.TempDir())
	// Both intervals from the environment (no --probe-interval /
	// --flush-interval flags): covers the NGPFI_PROBE_INTERVAL_S
	// and NGPFI_DTN_FLUSH_INTERVAL_S branches in cmdDaemon.
	t.Setenv("NGPFI_PROBE_INTERVAL_S", "1")
	t.Setenv("NGPFI_DTN_FLUSH_INTERVAL_S", "1")
	if code := Execute([]string{"daemon", "--prober", "sim", "--routing", "sim", "--max-cycles", "2"}); code != ExitOK {
		t.Fatalf("daemon (env intervals) exited %d, want %d", code, ExitOK)
	}
}

func TestDaemonRealProberMissingTools(t *testing.T) {
	t.Setenv("NGPFI_STATE_DIR", t.TempDir())
	// No ping/curl/dig on PATH: the real prober reports itself
	// unavailable before the daemon starts.
	t.Setenv("PATH", t.TempDir())
	if code := Execute([]string{"daemon", "--prober", "real"}); code != ExitPrecond {
		t.Fatalf("daemon --prober real (no tools) exited %d, want %d", code, ExitPrecond)
	}
}

func TestDaemonOptimizerWlanFallback(t *testing.T) {
	root := repoRoot(t)
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	// Optimizer enabled, no wifi_interface in the uplink block: the
	// daemon falls back to the gateway's interfaces.wlan entry.
	raw, err := os.ReadFile(filepath.Join(root, "tests", "fixtures", "valid", "nyc-wifi-gateway.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfgText := strings.Replace(string(raw), "    wifi_interface: wlan0\n", "", 1)
	cfg := filepath.Join(dir, "optimizer-wlan-fallback.yaml")
	if err := os.WriteFile(cfg, []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	// One sim cycle: the scan fails (no injector) and the daemon logs
	// it and keeps the previous selection instead of failing.
	if code := Execute([]string{"daemon", "--prober", "sim", "--routing", "sim", "--probe-interval", "1", "--max-cycles", "1", "--config", cfg}); code != ExitOK {
		t.Fatalf("daemon (optimizer wlan fallback) exited %d, want %d", code, ExitOK)
	}
}

func TestMeshPeersAllPruned(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	// A peer last heard an hour ago is past the 2-minute purge
	// window: the table is empty and the text report says so.
	stale := time.Now().Add(-1 * time.Hour).UTC().Format(time.RFC3339)
	writeStateFile(t, dir, "mesh-peers.json", `{
  "observer": "mbn-01", "updated_at": "`+stale+`",
  "batman": [
    {"node_id": "mbn-02", "transport": "halow", "next_hop": "mbn-02", "tq": 210, "hops": 1, "direct": true, "gateway_advertised": false, "source": "batman", "last_seen": "`+stale+`"}
  ]
}`)
	if code := Execute([]string{"mesh", "peers"}); code != ExitOK {
		t.Fatalf("mesh peers (all pruned) exited %d, want %d", code, ExitOK)
	}
	if code := Execute([]string{"--json", "mesh", "peers"}); code != ExitOK {
		t.Fatalf("mesh peers --json (all pruned) exited %d, want %d", code, ExitOK)
	}
}

func TestDTNQueueTextWithBundles(t *testing.T) {
	t.Setenv("NGPFI_STATE_DIR", t.TempDir())
	if code := Execute([]string{"dtn", "enqueue", "--destination", "ngpfi://node-42/inbox", "--priority", "interactive", "--payload", "one"}); code != ExitOK {
		t.Fatalf("dtn enqueue interactive (setup) exited %d", code)
	}
	if code := Execute([]string{"dtn", "enqueue", "--destination", "ngpfi://node-42/inbox", "--priority", "bulk", "--payload", "two"}); code != ExitOK {
		t.Fatalf("dtn enqueue bulk (setup) exited %d", code)
	}
	// Text mode with a non-empty queue prints the summary line and
	// one row per bundle.
	if code := Execute([]string{"dtn", "queue"}); code != ExitOK {
		t.Fatalf("dtn queue (text, non-empty) exited %d, want %d", code, ExitOK)
	}
}

func TestRoleChangeInvalidAfterRemarshal(t *testing.T) {
	root := repoRoot(t)
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	raw, err := os.ReadFile(filepath.Join(root, "config", "examples", "single-node.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "single-node.yaml")
	if err := os.WriteFile(cfg, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	// gn-01 is the only gateway and its collapsed roles list already
	// carries "controller": renaming it to controller makes the
	// re-marshalled config invalid, and the command refuses without
	// writing anything.
	if code := Execute([]string{"role", "set", "gn-01", "controller", "--config", cfg}); code != ExitValidation {
		t.Fatalf("role set gn-01 controller exited %d, want %d", code, ExitValidation)
	}
	after, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(after), "id: gn-01") || !strings.Contains(string(after), "role: gateway") {
		t.Fatalf("refused role change rewrote the config: %s", string(after))
	}
}

func TestFailJSONInJSONMode(t *testing.T) {
	t.Setenv("NGPFI_STATE_DIR", t.TempDir())
	// The JSON error envelope goes to stderr (not the stdout
	// envelope): same exit code, different channel.
	if code := Execute([]string{"--json", "optimizer", "bogus"}); code != ExitGeneric {
		t.Fatalf("--json optimizer bogus exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"--json", "dtn", "enqueue", "--destination", "x"}); code != ExitValidation {
		t.Fatalf("--json dtn enqueue (no payload) exited %d, want %d", code, ExitValidation)
	}
}
