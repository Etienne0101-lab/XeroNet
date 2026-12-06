package controller

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ngpfi/cli/internal/config"
)

func mustLoad(t *testing.T, path string) *config.Config {
	t.Helper()
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestInventorySingleGateway(t *testing.T) {
	cfg := mustLoad(t, "../../../tests/fixtures/valid/full-five-node.yaml")
	inv := BuildInventory(cfg)
	if len(inv.Nodes) != 5 {
		t.Fatalf("nodes = %d, want 5", len(inv.Nodes))
	}
	if inv.HAPair != nil {
		t.Error("single-gateway config must not have an HA pair")
	}
	if inv.Nodes[0].MgmtIP != "10.20.99.1" {
		t.Errorf("gn-01 mgmt ip = %q, want 10.20.99.1", inv.Nodes[0].MgmtIP)
	}
	// Mgmt IPs are unique and in config order.
	seen := map[string]bool{}
	for _, n := range inv.Nodes {
		if n.MgmtIP == "" {
			t.Errorf("node %s has no mgmt ip", n.ID)
		}
		if seen[n.MgmtIP] {
			t.Errorf("duplicate mgmt ip %s", n.MgmtIP)
		}
		seen[n.MgmtIP] = true
	}
	if !strings.HasSuffix(inv.GeneratedFrom, "full-five-node.yaml") {
		t.Errorf("generated_from = %q, want the config path", inv.GeneratedFrom)
	}
	if inv.Nodes[0].HAPeer == nil || inv.Nodes[0].HAPeer.Priority != 100 || inv.Nodes[0].HAPeer.State != "MASTER" {
		t.Errorf("single gateway HAPeer = %+v, want 100/MASTER", inv.Nodes[0].HAPeer)
	}
}

func TestInventoryHAPair(t *testing.T) {
	// No 2-gateway example config ships yet (O-4: do not edit
	// full-five-node.yaml), so the pair is built by appending a
	// second gateway to the loaded 5-node config in memory.
	cfg := mustLoad(t, "../../../tests/fixtures/valid/full-five-node.yaml")
	cfg.Nodes = append(append([]config.Node{}, cfg.Nodes...), config.Node{ID: "gn-02", Role: "gateway", Hardware: "x86_64"})
	inv := BuildInventory(cfg)
	if inv.HAPair == nil {
		t.Fatal("two-gateway config must have an HA pair")
	}
	if inv.HAPair.VirtualIP != "10.20.0.1" || inv.HAPair.VRID != 51 {
		t.Errorf("ha pair = %+v, want VIP 10.20.0.1 / VRID 51", inv.HAPair)
	}
	if len(inv.HAPair.Members) != 2 {
		t.Errorf("ha members = %v, want 2", inv.HAPair.Members)
	}
	byID := map[string]InventoryNode{}
	for _, n := range inv.Nodes {
		byID[n.ID] = n
	}
	if byID["gn-01"].HAPeer.Priority != 100 || byID["gn-01"].HAPeer.State != "MASTER" {
		t.Errorf("gn-01 ha = %+v, want 100/MASTER", byID["gn-01"].HAPeer)
	}
	if byID["gn-02"].HAPeer.Priority != 90 || byID["gn-02"].HAPeer.State != "BACKUP" {
		t.Errorf("gn-02 ha = %+v, want 90/BACKUP", byID["gn-02"].HAPeer)
	}
	if byID["gn-01"].MgmtIP != "10.20.99.1" || byID["gn-02"].MgmtIP != "10.20.99.6" {
		t.Errorf("mgmt ips = %q / %q, want 10.20.99.1 / 10.20.99.6 (1 + config index; gn-02 was appended sixth)", byID["gn-01"].MgmtIP, byID["gn-02"].MgmtIP)
	}
}

func TestValidateRoles(t *testing.T) {
	cfg := mustLoad(t, "../../../tests/fixtures/valid/full-five-node.yaml")
	warns, errs := ValidateRoles(cfg)
	if len(errs) != 0 {
		t.Errorf("full-five-node errors = %v, want none", errs)
	}
	if len(warns) != 0 {
		t.Errorf("full-five-node warnings = %v, want none", warns)
	}

	// Two controllers is a hard error.
	cfg2 := *cfg
	cfg2.Nodes = append(append([]config.Node{}, cfg.Nodes...), config.Node{ID: "cn-02", Role: "controller", Hardware: "x86_64"})
	_, errs = ValidateRoles(&cfg2)
	if len(errs) == 0 {
		t.Error("two controllers must be an error")
	}
	// Wrong id prefix is a hard error.
	cfg3 := *cfg
	cfg3.Nodes = append([]config.Node{}, cfg.Nodes...)
	cfg3.Nodes[0].ID = "gw-01"
	_, errs = ValidateRoles(&cfg3)
	if len(errs) == 0 {
		t.Error("gateway id without gn- prefix must be an error")
	}
	// Three gateways is a hard error.
	cfg4 := *cfg
	cfg4.Nodes = append(append([]config.Node{}, cfg.Nodes...),
		config.Node{ID: "gn-02", Role: "gateway", Hardware: "x86_64"},
		config.Node{ID: "gn-03", Role: "gateway", Hardware: "x86_64"})
	_, errs = ValidateRoles(&cfg4)
	if len(errs) == 0 {
		t.Error("three gateways must be an error")
	}
	// No gateway is a warning, not an error.
	cfg5 := *cfg
	cfg5.Nodes = []config.Node{cfg.Nodes[1], cfg.Nodes[2]} // mbn-01, en-01
	warns, errs = ValidateRoles(&cfg5)
	if len(errs) != 0 {
		t.Errorf("no-gateway errors = %v, want none", errs)
	}
	if len(warns) == 0 {
		t.Error("no-gateway must warn")
	}
}

func TestEvaluate(t *testing.T) {
	now := time.Now().UTC()
	snap := Snapshot{
		TierHealth: map[string]bool{"P1": false, "P2": false, "P3": false, "P4": false},
		Active: "P4", DTNDepth: 150, DTNOldestAgeS: 4000,
		DeadmeshActive: true, OptimizerEnabled: true, OptimizerCandidates: 0,
	}
	// First cycle: conditions true but durations not elapsed.
	firstSeen := map[string]time.Time{}
	states := Evaluate(snap, firstSeen, now)
	byName := map[string]AlertState{}
	for _, s := range states {
		byName[s.Alert] = s
	}
	for _, name := range []string{"UplinkTierDown", "AllUplinksDown", "DTNBacklogHigh", "DTNOldestBundleStale", "OptimizerNoCandidates"} {
		if _, ok := byName[name]; !ok {
			t.Errorf("%s missing on first cycle", name)
		}
	}
	// DeadmeshActiveWhileUplinkUp must NOT fire (active is P4).
	if _, ok := byName["DeadmeshActiveWhileUplinkUp"]; ok {
		t.Error("DeadmeshActiveWhileUplinkUp must not fire while active is P4")
	}
	// HAPromotion must not fire without HA state.
	if _, ok := byName["HAPromotion"]; ok {
		t.Error("HAPromotion must not fire without HA state")
	}
	for _, s := range states {
		if s.Firing {
			t.Errorf("%s firing on first cycle, want pending (for-duration)", s.Alert)
		}
	}
	// After the durations elapse, everything fires.
	later := now.Add(11 * time.Minute)
	for _, s := range states {
		firstSeen[s.Alert] = s.Since
	}
	states = Evaluate(snap, firstSeen, later)
	for _, s := range states {
		if !s.Firing {
			t.Errorf("%s not firing after durations elapsed", s.Alert)
		}
	}
	// HAPromotion fires immediately on a master change.
	snap2 := Snapshot{TierHealth: map[string]bool{"P1": true}, Active: "P1",
		HA: &HAState{Node: "gn-02", State: "MASTER"}, PrevHA: &HAState{Node: "gn-01", State: "MASTER"}}
	states = Evaluate(snap2, map[string]time.Time{}, now)
	if len(states) != 1 || states[0].Alert != "HAPromotion" || !states[0].Firing {
		t.Errorf("HAPromotion = %+v, want one firing entry", states)
	}
	// All healthy: nothing.
	snap3 := Snapshot{TierHealth: map[string]bool{"P1": true, "P2": true, "P3": true, "P4": true}, Active: "P1"}
	if states := Evaluate(snap3, map[string]time.Time{}, now); len(states) != 0 {
		t.Errorf("healthy snapshot evaluated %v, want none", states)
	}
	// Deadmesh active while P1 is up is critical.
	snap4 := Snapshot{TierHealth: map[string]bool{"P1": true, "P2": true, "P3": true, "P4": true},
		Active: "P1", DeadmeshActive: true}
	states = Evaluate(snap4, map[string]time.Time{"DeadmeshActiveWhileUplinkUp": now.Add(-6 * time.Minute)}, now)
	if len(states) != 1 || states[0].Alert != "DeadmeshActiveWhileUplinkUp" || !states[0].Firing {
		t.Errorf("deadmesh-while-up = %+v, want one firing entry", states)
	}
}

func TestAlertsFileRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadAlerts(dir); err != nil {
		t.Fatalf("missing alerts.json must read as empty, got %v", err)
	}
	firing := []FiringAlert{{Alert: "UplinkTierDown", Severity: "warning", Since: time.Now().UTC().Format(time.RFC3339), Detail: "P1 down", Expr: "expr"}}
	if err := WriteAlerts(dir, firing); err != nil {
		t.Fatal(err)
	}
	got, err := ReadAlerts(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Alert != "UplinkTierDown" {
		t.Errorf("round trip = %+v", got)
	}
	// Empty write keeps an empty array (never null).
	if err := WriteAlerts(dir, nil); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "alerts.json"))
	if strings.Contains(string(data), `"firing": null`) {
		t.Error("empty alerts.json must not contain a null firing array")
	}
}

func TestAggregateUnprovisionedAndLocal(t *testing.T) {
	// Unprovisioned: nil config.
	rep := Aggregate(t.TempDir(), nil, "", 0)
	if rep.Provisioned || rep.Overall != "degraded" || len(rep.Nodes) != 0 {
		t.Errorf("unprovisioned report = %+v", rep)
	}

	// Local gateway, P1 up, one mesh peer, one unreachable remote.
	dir := t.TempDir()
	cfg := mustLoad(t, "../../../tests/fixtures/valid/full-five-node.yaml")
	writeJSON(t, dir, "probe-state.json", map[string]interface{}{
		"updated_at": time.Now().UTC().Format(time.RFC3339), "active": "P1", "p1_source": "depin",
		"transitions": 2, "dtn_enabled": false,
		"tiers": map[string]interface{}{
			"P1": map[string]interface{}{"health": "up", "latency_ms": 20},
			"P2": map[string]interface{}{"health": "down", "latency_ms": -1},
			"P3": map[string]interface{}{"health": "down", "latency_ms": -1},
			"P4": map[string]interface{}{"health": "up", "latency_ms": 100},
		},
	})
	writeJSON(t, dir, "mesh-peers.json", map[string]interface{}{
		"observer": "mbn-01",
		"batman": []map[string]interface{}{
			{"node_id": "mbn-01", "transport": "halow", "next_hop": "mbn-01", "tq": 255,
				"last_seen": time.Now().UTC().Format(time.RFC3339)},
		},
	})
	rep = Aggregate(dir, cfg, "gn-01", 0)
	if !rep.Provisioned || rep.Overall != "degraded" {
		t.Errorf("overall = %q, want degraded (unreachable remote nodes)", rep.Overall)
	}
	byID := map[string]NodeHealth{}
	for _, n := range rep.Nodes {
		byID[n.ID] = n
	}
	if byID["gn-01"].State != "ok" {
		t.Errorf("gn-01 = %+v, want ok", byID["gn-01"])
	}
	if byID["mbn-01"].State != "ok" || byID["mbn-01"].LastSeen == nil {
		t.Errorf("mbn-01 = %+v, want ok with last_seen", byID["mbn-01"])
	}
	if byID["en-01"].State != "unreachable" || !strings.Contains(byID["en-01"].Detail, "no agent protocol") {
		t.Errorf("en-01 = %+v, want unreachable with the no-agent-protocol detail", byID["en-01"])
	}
	if byID["cn-01"].State != "unreachable" {
		t.Errorf("cn-01 = %+v, want unreachable", byID["cn-01"])
	}
}

func TestAggregateStale(t *testing.T) {
	dir := t.TempDir()
	cfg := mustLoad(t, "../../../tests/fixtures/valid/full-five-node.yaml")
	writeJSON(t, dir, "probe-state.json", map[string]interface{}{
		"updated_at": time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339),
		"active": "P1", "tiers": map[string]interface{}{},
	})
	rep := Aggregate(dir, cfg, "gn-01", 0)
	byID := map[string]NodeHealth{}
	for _, n := range rep.Nodes {
		byID[n.ID] = n
	}
	if byID["gn-01"].State != "stale" {
		t.Errorf("gn-01 = %+v, want stale (probe-state 10m old)", byID["gn-01"])
	}
}

func TestAggregateP4Degraded(t *testing.T) {
	dir := t.TempDir()
	cfg := mustLoad(t, "../../../tests/fixtures/valid/full-five-node.yaml")
	writeJSON(t, dir, "probe-state.json", map[string]interface{}{
		"updated_at": time.Now().UTC().Format(time.RFC3339), "active": "P4", "dtn_enabled": true,
		"tiers": map[string]interface{}{
			"P4": map[string]interface{}{"health": "up", "latency_ms": 100},
		},
	})
	rep := Aggregate(dir, cfg, "gn-01", 0)
	if rep.Overall != "degraded" {
		t.Errorf("overall = %q, want degraded on P4", rep.Overall)
	}
	for _, n := range rep.Nodes {
		if n.ID == "gn-01" && n.State != "degraded" {
			t.Errorf("gn-01 = %+v, want degraded on P4", n)
		}
	}
}

func writeJSON(t *testing.T, dir, name string, v interface{}) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		t.Fatal(err)
	}
}
