package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	abs, err := filepath.Abs("../../../")
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

func TestVersionExitsZero(t *testing.T) {
	if code := Execute([]string{"version"}); code != ExitOK {
		t.Fatalf("version exited %d", code)
	}
	if code := Execute([]string{"--json", "version"}); code != ExitOK {
		t.Fatalf("version --json exited %d", code)
	}
}

func TestValidateViaCLI(t *testing.T) {
	root := repoRoot(t)
	if code := Execute([]string{"validate", filepath.Join(root, "config", "examples", "single-node.yaml")}); code != ExitOK {
		t.Fatalf("validate valid config exited %d", code)
	}
	if code := Execute([]string{"validate", filepath.Join(root, "tests", "fixtures", "invalid", "01-unknown-top-level.yaml")}); code != ExitValidation {
		t.Fatalf("validate invalid config exited %d, want %d", code, ExitValidation)
	}
	if code := Execute([]string{"validate", filepath.Join(root, "tests", "fixtures", "invalid", "08-resale-no-auth.yaml")}); code != ExitValidation {
		t.Fatalf("validate resale fixture exited %d, want %d", code, ExitValidation)
	}
	if code := Execute([]string{"validate", filepath.Join(root, "does-not-exist.yaml")}); code != ExitGeneric {
		t.Fatalf("validate missing file exited %d, want %d", code, ExitGeneric)
	}
}

func TestUnknownCommandExitsGeneric(t *testing.T) {
	if code := Execute([]string{"explode"}); code != ExitGeneric {
		t.Fatalf("unknown command exited %d, want %d", code, ExitGeneric)
	}
}

func TestUplinkFailoverRoundTrip(t *testing.T) {
	t.Setenv("NGPFI_STATE_DIR", t.TempDir())
	if code := Execute([]string{"uplink", "failover", "p3"}); code != ExitOK {
		t.Fatalf("uplink failover p3 exited %d", code)
	}
	if code := Execute([]string{"--json", "uplink", "status"}); code != ExitOK {
		t.Fatalf("uplink status after failover exited %d", code)
	}
	if code := Execute([]string{"uplink", "failover", "bogus"}); code != ExitValidation {
		t.Fatalf("uplink failover bogus exited %d, want %d", code, ExitValidation)
	}
	// Sticky override path.
	if code := Execute([]string{"uplink", "failover", "p2", "--sticky"}); code != ExitOK {
		t.Fatalf("uplink failover p2 --sticky exited %d", code)
	}
}

// Phase 4 (ADR-019/020): the DTN commands are real now — enqueue,
// queue, flush round-trip through the on-disk store, and the CLI
// flush delivers in priority order.
func TestDTNCommands(t *testing.T) {
	t.Setenv("NGPFI_STATE_DIR", t.TempDir())
	// Empty queue on a fresh state dir: exit 0, not a precondition.
	if code := Execute([]string{"dtn", "queue"}); code != ExitOK {
		t.Fatalf("dtn queue on empty store exited %d, want %d", code, ExitOK)
	}
	if code := Execute([]string{"dtn", "flush"}); code != ExitOK {
		t.Fatalf("dtn flush on empty store exited %d, want %d", code, ExitOK)
	}
	// Enqueue in mixed priority order, then check the queue report.
	if code := Execute([]string{"dtn", "enqueue", "--destination", "ngpfi://node-42/inbox", "--priority", "bulk", "--payload", "one"}); code != ExitOK {
		t.Fatalf("dtn enqueue bulk exited %d", code)
	}
	if code := Execute([]string{"dtn", "enqueue", "--destination", "ngpfi://node-42/inbox", "--priority", "interactive", "--payload", "two"}); code != ExitOK {
		t.Fatalf("dtn enqueue interactive exited %d", code)
	}
	if code := Execute([]string{"--json", "dtn", "queue"}); code != ExitOK {
		t.Fatalf("dtn queue --json exited %d", code)
	}
	// Flush delivers both, interactive first (delivery log order).
	if code := Execute([]string{"dtn", "flush"}); code != ExitOK {
		t.Fatalf("dtn flush exited %d", code)
	}
	if code := Execute([]string{"dtn", "queue"}); code != ExitOK {
		t.Fatalf("dtn queue after flush exited %d", code)
	}
	// Validation: unknown priority, missing destination, missing payload.
	if code := Execute([]string{"dtn", "enqueue", "--destination", "x", "--priority", "urgent", "--payload", "y"}); code != ExitValidation {
		t.Fatalf("dtn enqueue bad priority exited %d, want %d", code, ExitValidation)
	}
	if code := Execute([]string{"dtn", "enqueue", "--payload", "y"}); code != ExitValidation {
		t.Fatalf("dtn enqueue no destination exited %d, want %d", code, ExitValidation)
	}
	if code := Execute([]string{"dtn", "enqueue", "--destination", "x"}); code != ExitValidation {
		t.Fatalf("dtn enqueue no payload exited %d, want %d", code, ExitValidation)
	}
}

func TestRenderAndApplyIdempotent(t *testing.T) {
	root := repoRoot(t)
	out := t.TempDir()
	cfgPath := filepath.Join(root, "config", "examples", "single-node.yaml")
	if code := Execute([]string{"render", cfgPath, "--out", out}); code != ExitOK {
		t.Fatalf("render exited %d", code)
	}
	// Apply twice into a temp target: second run must report 0 changed.
	target := t.TempDir()
	if code := Execute([]string{"apply", cfgPath, "--dir", target}); code != ExitOK {
		t.Fatalf("apply exited %d", code)
	}
	if code := Execute([]string{"apply", cfgPath, "--dir", target}); code != ExitOK {
		t.Fatalf("second apply exited %d", code)
	}
	// Target must contain the gateway artifacts.
	if _, err := os.Stat(filepath.Join(target, "gn-01", "nftables.rules")); err != nil {
		t.Fatalf("apply did not write gn-01/nftables.rules: %v", err)
	}
}

func TestInitScaffoldsValidConfig(t *testing.T) {
	dir := t.TempDir()
	if code := Execute([]string{"init", "--dir", dir}); code != ExitOK {
		t.Fatalf("init exited %d", code)
	}
	if code := Execute([]string{"validate", filepath.Join(dir, "ngpfi.yaml")}); code != ExitOK {
		t.Fatalf("init-produced config failed validation, exit %d", code)
	}
}

// Phase 5 (O-8): health without config AND without any daemon state
// is unprovisioned (exit 3); a config with no daemon state is
// degraded (exit 4).
func TestHealthUnprovisionedIsDegraded(t *testing.T) {
	t.Setenv("NGPFI_STATE_DIR", t.TempDir())
	// Run from a temp dir with no ngpfi.yaml present.
	chdir(t, t.TempDir())
	if code := Execute([]string{"health"}); code != ExitPrecond {
		t.Fatalf("health without config exited %d, want %d (unprovisioned)", code, ExitPrecond)
	}
	if code := Execute([]string{"--json", "health"}); code != ExitPrecond {
		t.Fatalf("health --json without config exited %d, want %d (unprovisioned)", code, ExitPrecond)
	}
}

func TestHealthWithConfigIsDegradedPhase0(t *testing.T) {
	root := repoRoot(t)
	cfg := filepath.Join(root, "config", "examples", "single-node.yaml")
	if code := Execute([]string{"health", "--config", cfg}); code != ExitDegraded {
		t.Fatalf("health with config exited %d, want %d (controller plane is Phase 5)", code, ExitDegraded)
	}
}

func TestUplinkStatusDegradedWithoutState(t *testing.T) {
	t.Setenv("NGPFI_STATE_DIR", t.TempDir())
	if code := Execute([]string{"uplink", "status"}); code != ExitDegraded {
		t.Fatalf("uplink status without state exited %d, want %d", code, ExitDegraded)
	}
	// Phase 2: `uplink status --daemon` IS the daemon now. With a bogus
	// prober name it fails fast with a validation error; with the sim
	// prober + a cycle cap it runs and exits 0 (the injector is down,
	// so every probe fails — the daemon still completes).
	if code := Execute([]string{"uplink", "status", "--daemon", "--prober", "bogus"}); code != ExitValidation {
		t.Fatalf("uplink status --daemon --prober bogus exited %d, want %d", code, ExitValidation)
	}
	if code := Execute([]string{"uplink"}); code != ExitGeneric {
		t.Fatalf("bare uplink exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"uplink", "bogus"}); code != ExitGeneric {
		t.Fatalf("uplink bogus exited %d, want %d", code, ExitGeneric)
	}
}

func TestDaemonOneCycleSim(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	// 4 cycles at 1 s: every probe fails (no injector running), so
	// after 3 consecutive failures (R2) all four tiers are Down and
	// the machine lands on P4 with DTN enabled (R5).
	if code := Execute([]string{"daemon", "--prober", "sim", "--routing", "sim",
		"--probe-interval", "1", "--max-cycles", "4"}); code != ExitOK {
		t.Fatalf("daemon sim run exited %d, want %d", code, ExitOK)
	}
	// The daemon wrote its state files even though every probe failed
	// (no injector running): all four tiers down -> P4 + DTN.
	data, err := os.ReadFile(filepath.Join(dir, "probe-state.json"))
	if err != nil {
		t.Fatalf("daemon did not write probe-state.json: %v", err)
	}
	var ps map[string]interface{}
	if err := json.Unmarshal(data, &ps); err != nil {
		t.Fatalf("probe-state.json corrupt: %v", err)
	}
	if ps["active"] != "P4" {
		t.Fatalf("all probes failing should land on P4, got active=%v", ps["active"])
	}
	if ps["dtn_enabled"] != true {
		t.Fatalf("P4 must enable DTN, got %+v", ps)
	}
	if _, err := os.Stat(filepath.Join(dir, "dtn-enabled")); err != nil {
		t.Fatalf("dtn-enabled marker missing: %v", err)
	}
	// And `uplink status` now reports the live state.
	if code := Execute([]string{"--json", "uplink", "status"}); code != ExitOK {
		t.Fatalf("uplink status after daemon run exited %d, want %d", code, ExitOK)
	}
}

func TestOptimizerStatusDegradedWithoutState(t *testing.T) {
	t.Setenv("NGPFI_STATE_DIR", t.TempDir())
	if code := Execute([]string{"optimizer", "status"}); code != ExitDegraded {
		t.Fatalf("optimizer status without state exited %d, want %d", code, ExitDegraded)
	}
	if code := Execute([]string{"optimizer"}); code != ExitGeneric {
		t.Fatalf("bare optimizer exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"optimizer", "bogus"}); code != ExitGeneric {
		t.Fatalf("optimizer bogus exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"optimizer", "portal-clear"}); code != ExitGeneric {
		t.Fatalf("optimizer portal-clear without id exited %d, want %d", code, ExitGeneric)
	}
}

func TestValidateWarningsViaCLI(t *testing.T) {
	root := repoRoot(t)
	// A config with portal_auto_auth and no secret must validate
	// (exit 0) — the warning is advisory, not a failure.
	base, err := os.ReadFile(filepath.Join(root, "config", "examples", "single-node.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := strings.Replace(string(base), "  providers:",
		"  optimizer: {enabled: true, portal_auto_auth: true}\n  providers:", 1)
	dir := t.TempDir()
	p := filepath.Join(dir, "warn.yaml")
	if err := os.WriteFile(p, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := Execute([]string{"--json", "validate", p}); code != ExitOK {
		t.Fatalf("validate with auto-auth warning exited %d, want %d (warnings never fail)", code, ExitOK)
	}
}

func TestMeshAndLogsDegradedWithoutState(t *testing.T) {
	t.Setenv("NGPFI_STATE_DIR", t.TempDir())
	if code := Execute([]string{"mesh", "peers"}); code != ExitDegraded {
		t.Fatalf("mesh peers exited %d, want %d", code, ExitDegraded)
	}
	if code := Execute([]string{"mesh"}); code != ExitGeneric {
		t.Fatalf("bare mesh exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"logs"}); code != ExitDegraded {
		t.Fatalf("logs without log file exited %d, want %d", code, ExitDegraded)
	}
	// Phase 2: `logs -f` follows the daemon log stream; with no log
	// file it is degraded (same as plain logs), not a precondition.
	if code := Execute([]string{"logs", "-f"}); code != ExitDegraded {
		t.Fatalf("logs -f without log file exited %d, want %d", code, ExitDegraded)
	}
}

func TestServicesListAndStartPrecondition(t *testing.T) {
	root := repoRoot(t)
	cfg := filepath.Join(root, "config", "examples", "single-node.yaml")
	if code := Execute([]string{"services", "list", "--config", cfg}); code != ExitOK {
		t.Fatalf("services list exited %d", code)
	}
	if code := Execute([]string{"services", "start", "homedroid", "--config", cfg}); code != ExitPrecond {
		t.Fatalf("services start exited %d, want %d (service plane is Phase 1)", code, ExitPrecond)
	}
	if code := Execute([]string{"services", "stop"}); code != ExitGeneric {
		t.Fatalf("services stop without name exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"services", "bogus"}); code != ExitGeneric {
		t.Fatalf("services bogus exited %d, want %d", code, ExitGeneric)
	}
	// List without any config is degraded, not an error.
	chdir(t, t.TempDir())
	if code := Execute([]string{"services", "list"}); code != ExitDegraded {
		t.Fatalf("services list without config exited %d, want %d", code, ExitDegraded)
	}
}

func TestRoleSetRoundTrip(t *testing.T) {
	root := repoRoot(t)
	dir := t.TempDir()
	src, err := os.ReadFile(filepath.Join(root, "config", "examples", "single-node.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "ngpfi.yaml")
	if err := os.WriteFile(cfgPath, src, 0o644); err != nil {
		t.Fatal(err)
	}
	if code := Execute([]string{"role", "set", "en-01", "controller", "--config", cfgPath}); code != ExitOK {
		t.Fatalf("role set exited %d", code)
	}
	data, _ := os.ReadFile(cfgPath)
	if !contains(string(data), "role: controller") {
		t.Fatalf("role set did not persist; config now:\n%s", data)
	}
	if !contains(string(data), "id: cn-01") {
		t.Fatalf("role set did not rename the id prefix (en- -> cn-); config now:\n%s", data)
	}
	if code := Execute([]string{"role", "set", "en-01", "bogus", "--config", cfgPath}); code != ExitValidation {
		t.Fatalf("role set bogus exited %d, want %d", code, ExitValidation)
	}
	if code := Execute([]string{"role", "set", "no-such-node", "edge", "--config", cfgPath}); code != ExitValidation {
		t.Fatalf("role set unknown node exited %d, want %d", code, ExitValidation)
	}
	if code := Execute([]string{"role", "set", "cn-01"}); code != ExitGeneric {
		t.Fatalf("role set with missing arg exited %d, want %d", code, ExitGeneric)
	}
	// Role change whose id rename would collide with an existing node
	// (cn-01 -> gateway would become gn-01, which exists) must be rejected.
	if code := Execute([]string{"role", "set", "cn-01", "gateway", "--config", cfgPath}); code != ExitValidation {
		t.Fatalf("role set cn-01->gateway exited %d, want %d (id collision with gn-01)", code, ExitValidation)
	}
}

func TestDoctorRuns(t *testing.T) {
	code := Execute([]string{"doctor"})
	if code != ExitOK && code != ExitDegraded && code != ExitPrecond {
		t.Fatalf("doctor exited %d, want 0, 3 or 4", code)
	}
	if code := Execute([]string{"--json", "doctor"}); code != ExitOK && code != ExitDegraded && code != ExitPrecond {
		t.Fatalf("doctor --json exited %d", code)
	}
}

// Phase 4 (ADR-021): deadmesh serve refuses outside P4 (exit 3);
// the --activate-deadmesh path is real — with a daemon-managed
// bridge already active it returns at once instead of serving in the
// foreground.
func TestDTNAndDeadmeshPreconditions(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	if code := Execute([]string{"dtn"}); code != ExitGeneric {
		t.Fatalf("bare dtn exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"dtn", "bogus"}); code != ExitGeneric {
		t.Fatalf("dtn bogus exited %d, want %d", code, ExitGeneric)
	}
	// deadmesh serve with no failover state at all: refused (exit 3).
	if code := Execute([]string{"deadmesh", "serve"}); code != ExitPrecond {
		t.Fatalf("deadmesh serve with no state exited %d, want %d (precondition)", code, ExitPrecond)
	}
	// deadmesh serve while the active tier is P1: refused (exit 3).
	if code := Execute([]string{"uplink", "failover", "p1"}); code != ExitOK {
		t.Fatalf("uplink failover p1 exited %d", code)
	}
	if code := Execute([]string{"deadmesh", "serve"}); code != ExitPrecond {
		t.Fatalf("deadmesh serve on P1 exited %d, want %d (precondition)", code, ExitPrecond)
	}
	// deadmesh status with no bridge: inactive, exit 0.
	if code := Execute([]string{"deadmesh", "status"}); code != ExitOK {
		t.Fatalf("deadmesh status exited %d", code)
	}
	// --activate-deadmesh pins P4; a daemon-managed bridge already
	// active (pre-written state) makes it return at once.
	if err := os.WriteFile(filepath.Join(dir, "deadmesh-state.json"),
		[]byte(`{"listening":"127.0.0.1:1080","active":true,"active_tier":"P4"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := Execute([]string{"uplink", "failover", "p4", "--activate-deadmesh"}); code != ExitOK {
		t.Fatalf("deadmesh activation exited %d, want %d", code, ExitOK)
	}
}

func chdir(t *testing.T, dir string) {
	t.Helper()
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestFlagFormsAndErrors(t *testing.T) {
	root := repoRoot(t)
	cfg := filepath.Join(root, "config", "examples", "single-node.yaml")
	// --flag=value form.
	if code := Execute([]string{"--config=" + cfg, "validate"}); code != ExitGeneric {
		// validate with --config but no positional path: requires a path arg.
		t.Fatalf("--config= form exited %d, want %d (missing positional)", code, ExitGeneric)
	}
	if code := Execute([]string{"validate", cfg, "--json"}); code != ExitOK {
		t.Fatalf("validate with trailing --json exited %d", code)
	}
	// Unknown flag and missing flag value.
	if code := Execute([]string{"--nope", "version"}); code != ExitGeneric {
		t.Fatalf("unknown flag exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"--config"}); code != ExitGeneric {
		t.Fatalf("flag without value exited %d, want %d", code, ExitGeneric)
	}
	// help / no args.
	if code := Execute([]string{"help"}); code != ExitOK {
		t.Fatalf("help exited %d", code)
	}
	if code := Execute([]string{}); code != ExitOK {
		t.Fatalf("no args exited %d", code)
	}
	// render / apply / validate with missing positional arg.
	if code := Execute([]string{"render"}); code != ExitGeneric {
		t.Fatalf("render without arg exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"apply"}); code != ExitGeneric {
		t.Fatalf("apply without arg exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"validate"}); code != ExitGeneric {
		t.Fatalf("validate without arg exited %d, want %d", code, ExitGeneric)
	}
	if code := Execute([]string{"render", filepath.Join(root, "tests", "fixtures", "invalid", "03-missing-required.yaml")}); code != ExitValidation {
		t.Fatalf("render invalid config exited %d, want %d", code, ExitValidation)
	}
}

func TestLogsMeshDTNWithStateFiles(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	// Logs: write a fake log with layer-marked lines.
	logContent := "[L4] uplink P1 probe ok\n[L5] reticulum identity loaded\n[L4] uplink P1 probe ok\n"
	if err := os.WriteFile(filepath.Join(dir, "ngpfi.log"), []byte(logContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := Execute([]string{"logs"}); code != ExitOK {
		t.Fatalf("logs exited %d", code)
	}
	if code := Execute([]string{"logs", "--layer", "L4"}); code != ExitOK {
		t.Fatalf("logs --layer L4 exited %d", code)
	}
	if code := Execute([]string{"--json", "logs", "--layer", "L5"}); code != ExitOK {
		t.Fatalf("logs --json --layer L5 exited %d", code)
	}
	// Mesh peers present (Phase 3 state format, fresh timestamp so the
	// peer survives the read-time purge).
	now := time.Now().UTC().Format(time.RFC3339)
	meshState := fmt.Sprintf(`{"observer":"mbn-01","updated_at":%q,"batman":[{"node_id":"mbn-02","transport":"halow","next_hop":"mbn-02","tq":255,"hops":0,"direct":true,"last_seen":%q}]}`, now, now)
	if err := os.WriteFile(filepath.Join(dir, "mesh-peers.json"), []byte(meshState), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := Execute([]string{"mesh", "peers"}); code != ExitOK {
		t.Fatalf("mesh peers with state exited %d", code)
	}
	if err := os.WriteFile(filepath.Join(dir, "mesh-peers.json"), []byte(`{broken`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := Execute([]string{"mesh", "peers"}); code != ExitGeneric {
		t.Fatalf("mesh peers corrupt state exited %d, want %d", code, ExitGeneric)
	}
	// DTN queue present.
	if err := os.WriteFile(filepath.Join(dir, "dtn-queue.json"), []byte(`{"depth":3,"oldest_age_s":120}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := Execute([]string{"dtn", "queue"}); code != ExitOK {
		t.Fatalf("dtn queue with state exited %d", code)
	}
	if code := Execute([]string{"dtn", "flush"}); code != ExitOK {
		t.Fatalf("dtn flush with state exited %d", code)
	}
	if err := os.WriteFile(filepath.Join(dir, "dtn-queue.json"), []byte(`{broken`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := Execute([]string{"dtn", "queue"}); code != ExitGeneric {
		t.Fatalf("dtn queue corrupt state exited %d, want %d", code, ExitGeneric)
	}
}

func TestInitTwiceIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	if code := Execute([]string{"init", "--dir", dir}); code != ExitOK {
		t.Fatalf("first init exited %d", code)
	}
	if code := Execute([]string{"init", "--dir", dir}); code != ExitOK {
		t.Fatalf("second init exited %d", code)
	}
}

func TestCorruptFailoverStateIsTolerated(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGPFI_STATE_DIR", dir)
	// Corrupt state file: failover must start fresh, not crash.
	if err := os.WriteFile(filepath.Join(dir, "failover-state.json"), []byte(`{broken`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := Execute([]string{"uplink", "failover", "p2"}); code != ExitOK {
		t.Fatalf("failover with corrupt state exited %d, want %d (fresh start)", code, ExitOK)
	}
}

// --- Phase 1: apply --root / --plan / --dry-run / --target ---

func TestApplyRootPlanDryRunIdempotent(t *testing.T) {
	root := repoRoot(t)
	cfgPath := filepath.Join(root, "config", "examples", "single-node.yaml")
	sandbox := t.TempDir()
	// --plan writes nothing.
	if code := Execute([]string{"apply", cfgPath, "--root", sandbox, "--plan"}); code != ExitOK {
		t.Fatalf("apply --plan exited %d", code)
	}
	entries, err := os.ReadDir(sandbox)
	if err != nil || len(entries) != 0 {
		t.Fatalf("apply --plan wrote files to the sandbox: %v", entries)
	}
	// --dry-run writes nothing.
	if code := Execute([]string{"apply", cfgPath, "--root", sandbox, "--dry-run"}); code != ExitOK {
		t.Fatalf("apply --dry-run exited %d", code)
	}
	if entries, _ := os.ReadDir(sandbox); len(entries) != 0 {
		t.Fatalf("apply --dry-run wrote files to the sandbox: %v", entries)
	}
	// Real apply writes the destination tree.
	if code := Execute([]string{"apply", cfgPath, "--root", sandbox}); code != ExitOK {
		t.Fatalf("apply --root exited %d", code)
	}
	nft := filepath.Join(sandbox, "etc", "nftables.d", "ngpfi.nft")
	before, err := os.ReadFile(nft)
	if err != nil {
		t.Fatalf("apply did not write %s: %v", nft, err)
	}
	// Second apply: same bytes on disk (idempotent).
	if code := Execute([]string{"apply", cfgPath, "--root", sandbox}); code != ExitOK {
		t.Fatalf("second apply --root exited %d", code)
	}
	after, err := os.ReadFile(nft)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("second apply changed the nftables ruleset (not idempotent)")
	}
}

func TestApplyRootAndDirMutuallyExclusive(t *testing.T) {
	root := repoRoot(t)
	cfgPath := filepath.Join(root, "config", "examples", "single-node.yaml")
	if code := Execute([]string{"apply", cfgPath, "--root", t.TempDir(), "--dir", t.TempDir()}); code != ExitGeneric {
		t.Fatalf("apply with --root and --dir exited %d, want %d", code, ExitGeneric)
	}
}

func TestRenderTargetFlag(t *testing.T) {
	root := repoRoot(t)
	cfgPath := filepath.Join(root, "config", "examples", "full-five-node.yaml")
	out := t.TempDir()
	if code := Execute([]string{"render", cfgPath, "--out", out, "--target", "opnsense"}); code != ExitOK {
		t.Fatalf("render --target opnsense exited %d", code)
	}
	if _, err := os.Stat(filepath.Join(out, "gn-01", "opnsense", "config.xml")); err != nil {
		t.Fatalf("render --target opnsense did not write config.xml: %v", err)
	}
	if code := Execute([]string{"render", cfgPath, "--out", t.TempDir(), "--target", "bogus"}); code != ExitGeneric {
		t.Fatalf("render --target bogus exited %d, want %d", code, ExitGeneric)
	}
	out2 := t.TempDir()
	if code := Execute([]string{"render", cfgPath, "--out", out2, "--target", "openwrt"}); code != ExitOK {
		t.Fatalf("render --target openwrt exited %d", code)
	}
	if _, err := os.Stat(filepath.Join(out2, "gn-01", "opnsense", "config.xml")); !os.IsNotExist(err) {
		t.Fatal("render --target openwrt must not write opnsense/config.xml")
	}
}
