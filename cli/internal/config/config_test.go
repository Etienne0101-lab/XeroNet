package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	abs, err := filepath.Abs("../../../")
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

// TestValidFixtures: the 3 example configs (also mirrored in
// tests/fixtures/valid/) and all 4 role profiles must validate.
func TestValidFixtures(t *testing.T) {
	root := repoRoot(t)
	valid := []string{
		"tests/fixtures/valid/single-node.yaml",
		"tests/fixtures/valid/three-node-mesh.yaml",
		"tests/fixtures/valid/full-five-node.yaml",
		"config/examples/single-node.yaml",
		"config/examples/three-node-mesh.yaml",
		"config/examples/full-five-node.yaml",
		"config/examples/nyc-wifi-gateway.yaml",
		"config/profiles/edge.yaml",
		"config/profiles/mbn.yaml",
		"config/profiles/gateway.yaml",
		"config/profiles/controller.yaml",
	}
	for _, rel := range valid {
		p := filepath.Join(root, rel)
		cfg, _, err := Load(p)
		if err != nil {
			t.Errorf("%s: expected valid, got error: %v", rel, err)
			continue
		}
		if len(cfg.Nodes) == 0 {
			t.Errorf("%s: validated but has no nodes", rel)
		}
	}
}

// TestInvalidFixtures: each of the 10 malformed fixtures must be rejected,
// and the error must name the failure class.
func TestInvalidFixtures(t *testing.T) {
	root := repoRoot(t)
	cases := []struct {
		file string
		want string
	}{
		{"01-unknown-top-level.yaml", "unknown key"},
		{"02-unknown-nested-key.yaml", "unknown key"},
		{"03-missing-required.yaml", "missing required key"},
		{"04-invalid-role.yaml", "not one of"},
		{"05-duplicate-node-id.yaml", "duplicate node id"},
		{"06-acca-no-rootable.yaml", "acca requires at least one node with rootable"},
		{"07-depin-no-provider.yaml", "no \"depin\" adapter config"},
		{"08-resale-no-auth.yaml", "resale: true requires legal.authorization_ref"},
		{"09-invalid-cidr.yaml", "not a valid CIDR"},
		{"10-invalid-enum.yaml", "not one of"},
	}
	for _, tc := range cases {
		p := filepath.Join(root, "tests", "fixtures", "invalid", tc.file)
		_, _, err := Load(p)
		if err == nil {
			t.Errorf("%s: expected rejection, config was accepted", tc.file)
			continue
		}
		ve, ok := err.(*ValidationError)
		if !ok {
			t.Errorf("%s: expected ValidationError, got %T: %v", tc.file, err, err)
			continue
		}
		joined := strings.Join(ve.Errors, " | ")
		if !strings.Contains(joined, tc.want) {
			t.Errorf("%s: error %q does not mention %q", tc.file, joined, tc.want)
		}
	}
}

// TestSemanticChecks covers contradictions the schema alone cannot express.
func TestSemanticChecks(t *testing.T) {
	base := func() string {
		b, err := os.ReadFile(filepath.Join(repoRoot(t), "config", "examples", "single-node.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	t.Run("overlapping subnets rejected", func(t *testing.T) {
		y := strings.Replace(base(), "client_pool: 10.20.10.0/24", "client_pool: 10.20.0.0/16", 1)
		if _, _, err := LoadBytes([]byte(y), "overlap"); err == nil {
			t.Error("overlapping client_pool/mesh_subnet was accepted")
		}
	})
	t.Run("gateway without uplinks rejected", func(t *testing.T) {
		y := strings.Replace(base(), "uplinks: [cellular, lora]", "uplinks: []", 1)
		if _, _, err := LoadBytes([]byte(y), "no-uplinks"); err == nil {
			t.Error("gateway with no uplinks was accepted")
		}
	})
	t.Run("resale with authorization_ref accepted", func(t *testing.T) {
		y := base() + "\nlegal: {resale: true, authorization_ref: AUTH-2026-001, jurisdiction: US-PA}\n"
		if _, _, err := LoadBytes([]byte(y), "resale-ok"); err != nil {
			t.Errorf("resale with authorization_ref was rejected: %v", err)
		}
	})
	t.Run("id prefix must match role", func(t *testing.T) {
		y := strings.Replace(base(), "id: gn-01", "id: en-01", 1)
		if _, _, err := LoadBytes([]byte(y), "prefix"); err == nil {
			t.Error("gateway node with en- prefix was accepted")
		}
	})
	t.Run("malformed YAML rejected", func(t *testing.T) {
		if _, _, err := LoadBytes([]byte("version: [\n"), "bad-yaml"); err == nil {
			t.Error("malformed YAML was accepted")
		}
	})
}

// TestOptimizerWarnings (Phase 2, ADR-012): portal auto-auth without a
// credentials secret file warns but does NOT fail validation; with a
// secret file there is no warning; an optimizer with no wlan interface
// warns as well.
func TestOptimizerWarnings(t *testing.T) {
	base := func() string {
		b, err := os.ReadFile(filepath.Join(repoRoot(t), "config", "profiles", "gateway.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		// The profile ships an optimizer block; the cases below insert
		// their own, so strip the shipped one for a clean base.
		return strings.Replace(string(b),
			"  optimizer:\n    enabled: true\n    wifi_interface: wlan0\n    portal_auto_auth: false\n", "", 1)
	}
	join := func(w []string) string { return strings.Join(w, " | ") }

	// Auto-auth without a secret: valid, one warning.
	y := strings.Replace(base(), "  providers:", "  optimizer: {enabled: true, portal_auto_auth: true}\n  providers:", 1)
	cfg, _, err := LoadBytes([]byte(y), "auto-auth-no-secret")
	if err != nil {
		t.Fatalf("auto-auth without secret must be valid (warn, not fail): %v", err)
	}
	w := Warnings(cfg)
	if len(w) != 1 || !strings.Contains(join(w), "portal_auto_auth") || !strings.Contains(join(w), "credentials_secret") {
		t.Fatalf("expected exactly the portal_auto_auth warning, got %v", w)
	}

	// Auto-auth WITH a secret: no warning.
	y = strings.Replace(base(), "  providers:", "  optimizer: {enabled: true, portal_auto_auth: true, credentials_secret: /var/lib/ngpfi/secrets/wifi-portal.conf}\n  providers:", 1)
	cfg, _, err = LoadBytes([]byte(y), "auto-auth-with-secret")
	if err != nil {
		t.Fatalf("auto-auth with secret must be valid: %v", err)
	}
	if w := Warnings(cfg); len(w) != 0 {
		t.Fatalf("expected no warnings with a credentials secret, got %v", w)
	}

	// Optimizer enabled but no wlan interface anywhere: warns.
	y = strings.Replace(base(), "interfaces: {wan: eth0, lan: eth1, mesh: eth2, mgmt: eth3, wlan: wlan0}",
		"interfaces: {wan: eth0, lan: eth1, mesh: eth2, mgmt: eth3}", 1)
	y = strings.Replace(y, "  providers:", "  optimizer: {enabled: true, wifi_interface: wlan0}\n  providers:", 1)
	cfg, _, err = LoadBytes([]byte(y), "optimizer-no-wlan")
	if err != nil {
		t.Fatalf("optimizer without wlan must be valid: %v", err)
	}
	if w := Warnings(cfg); len(w) == 0 || !strings.Contains(join(w), "no node declares an interfaces.wlan") {
		t.Fatalf("expected the no-wlan warning, got %v", w)
	}

	// Resale + auto-auth without secret: the resale rule still FAILS.
	y = strings.Replace(base(), "  providers:", "  optimizer: {enabled: true, portal_auto_auth: true}\n  providers:", 1)
	y += "\nlegal: {resale: true}\n"
	if _, _, err := LoadBytes([]byte(y), "resale-auto-auth"); err == nil {
		t.Fatal("resale without authorization_ref must still fail even with the optimizer warning")
	}
}
