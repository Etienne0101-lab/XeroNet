package doctor

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFile(path, content string, perm os.FileMode) error {
	return os.WriteFile(path, []byte(content), perm)
}

func TestRunReturnsChecksAndConsistentExitCode(t *testing.T) {
	rep := Run("/var/lib/ngpfi/reticulum")
	if len(rep.Checks) == 0 {
		t.Fatal("doctor returned no checks")
	}
	for _, c := range rep.Checks {
		if c.Name == "" || c.Detail == "" {
			t.Errorf("check with empty name/detail: %+v", c)
		}
		switch c.Severity {
		case Pass, Warn, Fail, Info:
		default:
			t.Errorf("unknown severity %q on %s", c.Severity, c.Name)
		}
	}
	want := 0
	switch {
	case rep.Failures > 0:
		want = 3
	case rep.Warnings > 0:
		want = 4
	}
	if got := rep.ExitCode(); got != want {
		t.Errorf("ExitCode() = %d, want %d (failures=%d warnings=%d)", got, want, rep.Failures, rep.Warnings)
	}
	// The check set must cover the four required areas.
	areas := map[string]bool{}
	for _, c := range rep.Checks {
		areas[c.Name] = true
	}
	for _, need := range []string{"hardware.memory", "hardware.disk", "network.interfaces", "radios.present", "power.supply", "security.firewall", "security.default-credentials"} {
		if !areas[need] {
			t.Errorf("doctor is missing required check %q", need)
		}
	}
}

func TestIdentityPermsFlagged(t *testing.T) {
	// Create a world-readable identity file and confirm doctor fails it.
	f := t.TempDir() + "/identity"
	if err := writeFile(f, "fake-identity", 0o644); err != nil {
		t.Fatal(err)
	}
	rep := Run(f)
	found := false
	for _, c := range rep.Checks {
		if c.Name == "security.identity-perms" {
			found = true
			if c.Severity != Fail {
				t.Errorf("world-readable identity should Fail, got %s: %s", c.Severity, c.Detail)
			}
		}
	}
	if !found {
		t.Error("identity-perms check missing")
	}
	// 0600 identity must pass.
	f2 := t.TempDir() + "/identity2"
	if err := writeFile(f2, "fake-identity", 0o600); err != nil {
		t.Fatal(err)
	}
	rep2 := Run(f2)
	for _, c := range rep2.Checks {
		if c.Name == "security.identity-perms" && c.Severity != Pass {
			t.Errorf("0600 identity should Pass, got %s: %s", c.Severity, c.Detail)
		}
	}
}

func TestControllerChecksAbsentAreInfo(t *testing.T) {
	// Empty state dir, no config: every controller check is Info,
	// never Fail (a node that is not a controller must not fail).
	dir := t.TempDir()
	checks := RunControllerChecks(dir, 0, false)
	if len(checks) != 6 {
		t.Fatalf("controller checks = %d, want 6", len(checks))
	}
	for _, c := range checks {
		if c.Severity != Info {
			t.Errorf("check %s = %s, want info on an unprovisioned node", c.Name, c.Severity)
		}
	}
}

func TestControllerChecksInstalled(t *testing.T) {
	dir := t.TempDir()
	// inventory.json (5 nodes, matches the config count).
	if err := os.MkdirAll(filepath.Join(dir, "inventory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "inventory", "inventory.json"),
		[]byte(`{"nodes":[{"id":"gn-01"},{"id":"mbn-01"},{"id":"mbn-02"},{"id":"en-01"},{"id":"cn-01"}],"generated_from":"x.yaml","generated_at":"2026-12-06T00:00:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Dashboards: two valid JSON files with uids.
	if err := os.MkdirAll(filepath.Join(dir, "dashboards"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []struct{ name, uid string }{
		{"ngpfi-uplink.json", "ngpfi-uplink"},
		{"ngpfi-dtn-deadmesh.json", "ngpfi-dtn"},
	} {
		if err := os.WriteFile(filepath.Join(dir, "dashboards", d.name),
			[]byte(`{"uid":"`+d.uid+`","panels":[]}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	checks := RunControllerChecks(dir, 5, true)
	byName := map[string]Check{}
	for _, c := range checks {
		byName[c.Name] = c
	}
	if byName["controller.inventory"].Severity != Pass {
		t.Errorf("inventory = %+v, want pass", byName["controller.inventory"])
	}
	if byName["controller.dashboards"].Severity != Pass {
		t.Errorf("dashboards = %+v, want pass", byName["controller.dashboards"])
	}
	// Node-count mismatch is a Fail.
	checks = RunControllerChecks(dir, 3, true)
	for _, c := range checks {
		if c.Name == "controller.inventory" && c.Severity != Fail {
			t.Errorf("inventory with count mismatch = %+v, want fail", c)
		}
	}
	// Corrupt inventory is a Fail.
	if err := os.WriteFile(filepath.Join(dir, "inventory", "inventory.json"), []byte(`{not json`), 0o644); err != nil {
		t.Fatal(err)
	}
	checks = RunControllerChecks(dir, 5, true)
	for _, c := range checks {
		if c.Name == "controller.inventory" && c.Severity != Fail {
			t.Errorf("corrupt inventory = %+v, want fail", c)
		}
	}
	// The API check is Info without a metrics-addr file (daemon down
	// is not a failure here), and HA is Info without keepalived.conf.
	for _, c := range checks {
		if (c.Name == "controller.api" || c.Name == "controller.ha") && c.Severity != Info {
			t.Errorf("%s = %+v, want info when absent", c.Name, c)
		}
	}
}

func TestControllerChecksAPIAuth(t *testing.T) {
	// Phase 6 (ADR-031): security.api-auth reads <state-dir>/metrics-addr
	// + <state-dir>/api-auth. Loopback binds pass without a token;
	// a non-loopback bind without a token warns; with a token it passes.
	// (0.0.0.0 stands in for a non-loopback bind — it means "all
	// interfaces" and fails the health GET fast, unlike an unroutable
	// MGMT IP which would eat the 2 s client timeout.)
	cases := []struct {
		name, addr, auth string
		want             Severity
	}{
		{"loopback without token", "127.0.0.1:9100", "none", Pass},
		{"all-interfaces without token", "0.0.0.0:9100", "none", Warn},
		{"all-interfaces with token", "0.0.0.0:9100", "token", Pass},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "metrics-addr"), []byte(tc.addr+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "api-auth"), []byte(tc.auth+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			var got *Check
			for _, c := range RunControllerChecks(dir, 0, false) {
				if c.Name == "security.api-auth" {
					c := c
					got = &c
				}
			}
			if got == nil {
				t.Fatal("security.api-auth check missing")
			}
			if got.Severity != tc.want {
				t.Errorf("security.api-auth = %s (%s), want %s", got.Severity, got.Detail, tc.want)
			}
		})
	}
	// No files at all: Info, never Fail.
	checks := RunControllerChecks(t.TempDir(), 0, false)
	for _, c := range checks {
		if c.Name == "security.api-auth" && c.Severity != Info {
			t.Errorf("security.api-auth without files = %s, want info", c.Severity)
		}
	}
}

func TestMetricTokens(t *testing.T) {
	cases := map[string][]string{
		`ngpfi_uplink_healthy{tier="P1"} == 0`:              {"ngpfi_uplink_healthy"},
		`sum(ngpfi_uplink_healthy) == 0`:                    {"ngpfi_uplink_healthy"},
		`sum(dtn_queue_depth) > 100`:                        {"dtn_queue_depth"},
		`changes(ngpfi_ha_master[5m]) > 0`:                  {"ngpfi_ha_master"},
		`ngpfi_deadmesh_active == 1 and on(instance) (ngpfi_uplink_active{tier!="P4"} == 1)`: {"ngpfi_deadmesh_active", "ngpfi_uplink_active"},
		`up{job="ngpfi-gateway"} == 0`:                      {"up"},
	}
	for expr, want := range cases {
		got := metricTokens(expr)
		if len(got) != len(want) {
			t.Errorf("metricTokens(%q) = %v, want %v", expr, got, want)
			continue
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("metricTokens(%q) = %v, want %v", expr, got, want)
			}
		}
	}
	if toks := metricTokens(`ngpfi_dtn_queue_depth > 100`); len(toks) != 1 || toks[0] != "ngpfi_dtn_queue_depth" {
		t.Errorf("the never-existed name must still be extracted: %v", toks)
	}
	if knownMetrics["ngpfi_dtn_queue_depth"] {
		t.Error("ngpfi_dtn_queue_depth must not be in the allow-list")
	}
}
