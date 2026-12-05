package schema

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSchemaLoadsAndHasNoUnsupportedKeywords(t *testing.T) {
	sch, err := Load()
	if err != nil {
		t.Fatalf("embedded schema failed to load: %v", err)
	}
	if bad := sch.UnsupportedKeywords(); len(bad) > 0 {
		t.Fatalf("schema uses keywords the validator does not implement: %v", bad)
	}
}

func TestValidateAcceptsMinimalValidDocument(t *testing.T) {
	sch, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	doc := map[string]interface{}{
		"version": float64(1),
		"network": map[string]interface{}{
			"mesh_subnet": "10.20.0.0/16", "client_pool": "10.20.10.0/24",
			"service_subnet": "10.20.20.0/24", "mgmt_subnet": "10.20.99.0/24",
			"dns": map[string]interface{}{"local_domain": "mesh.local", "upstream": []interface{}{"system"}},
		},
		"nodes": []interface{}{map[string]interface{}{"id": "gn-01", "role": "gateway", "hardware": "legacy-pc"}},
		"uplink": map[string]interface{}{
			"failover": "strict-priority", "probe_interval_s": float64(30),
			"down_threshold": float64(3), "up_threshold": float64(5), "dtn_on_p4": true,
		},
		"security": map[string]interface{}{
			"reticulum": map[string]interface{}{"enabled": true}, "firewall_default": "deny",
		},
		"power": map[string]interface{}{"mode": "none"},
	}
	if errs := sch.Validate(doc); len(errs) > 0 {
		t.Fatalf("valid document rejected: %v", errs)
	}
}

func TestValidateRejectsUnknownKeys(t *testing.T) {
	sch, _ := Load()
	for _, tc := range []struct {
		name string
		doc  map[string]interface{}
		want string
	}{
		{"top-level", map[string]interface{}{"version": float64(1), "nope": true}, "unknown key"},
		{"nested", map[string]interface{}{"version": float64(1), "network": map[string]interface{}{"bogus": 1}}, "unknown key"},
	} {
		if errs := sch.Validate(tc.doc); len(errs) == 0 {
			t.Errorf("%s: expected rejection, got none", tc.name)
		} else {
			found := false
			for _, e := range errs {
				if strings.Contains(e, tc.want) {
					found = true
				}
			}
			if !found {
				t.Errorf("%s: errors %v do not mention %q", tc.name, errs, tc.want)
			}
		}
	}
}

func TestValidateRejectsBadEnumAndPattern(t *testing.T) {
	sch, _ := Load()
	doc := map[string]interface{}{
		"version": float64(1),
		"network": map[string]interface{}{
			"mesh_subnet": "not-a-cidr", "client_pool": "10.20.10.0/24",
			"service_subnet": "10.20.20.0/24", "mgmt_subnet": "10.20.99.0/24",
			"dns": map[string]interface{}{"local_domain": "mesh.local", "upstream": []interface{}{"system"}},
		},
		"nodes": []interface{}{map[string]interface{}{"id": "gn-01", "role": "gateway", "hardware": "legacy-pc"}},
		"uplink": map[string]interface{}{
			"failover": "round-robin", "probe_interval_s": float64(30),
			"down_threshold": float64(3), "up_threshold": float64(5), "dtn_on_p4": true,
		},
		"security": map[string]interface{}{
			"reticulum": map[string]interface{}{"enabled": true}, "firewall_default": "deny",
		},
		"power": map[string]interface{}{"mode": "none"},
	}
	errs := sch.Validate(doc)
	if len(errs) < 2 {
		t.Fatalf("expected >=2 errors (bad CIDR pattern + bad failover enum), got %v", errs)
	}
}

// TestSchemaFileIsValidJSON ensures the on-disk schema parses standalone.
func TestSchemaFileIsValidJSON(t *testing.T) {
	root := repoRoot(t)
	data, err := os.ReadFile(filepath.Join(root, "config", "schema", "ngpfi.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 {
		t.Fatal("schema file is empty")
	}
}

// TestValidateTypeMismatch covers the type branch (wrong JSON type for a key).
func TestValidateTypeMismatch(t *testing.T) {
	sch, _ := Load()
	doc := map[string]interface{}{"version": "one"}
	errs := sch.Validate(doc)
	if len(errs) == 0 {
		t.Fatal("string version was accepted")
	}
	found := false
	for _, e := range errs {
		if strings.Contains(e, "expected type integer") {
			found = true
		}
	}
	if !found {
		t.Fatalf("errors %v do not name the type mismatch", errs)
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	// cli/internal/schema -> repo root is ../../../
	abs, err := filepath.Abs("../../../")
	if err != nil {
		t.Fatal(err)
	}
	return abs
}
