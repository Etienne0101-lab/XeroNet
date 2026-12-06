package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeJSONFile is a test helper: marshal v to path.
func writeJSONFile(t *testing.T, path string, v interface{}) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCollectMetricsFull(t *testing.T) {
	dir := t.TempDir()
	// probe-state.json: P1 active (nycwifi), P2/P3 down, P4 up.
	writeJSONFile(t, filepath.Join(dir, "probe-state.json"), ProbeState{
		UpdatedAt: time.Now().UTC(), Active: "P1", P1Source: "nycwifi",
		P1SourceScore: 78, Transitions: 3, DTNEnabled: false,
		Tiers: map[string]TierProbe{
			"P1": {Health: "up", LatencyMs: 25, FailCount: 0, OKCount: 9},
			"P2": {Health: "down", LatencyMs: -1, FailCount: 3},
			"P3": {Health: "down", LatencyMs: -1, FailCount: 3},
			"P4": {Health: "up", LatencyMs: 120},
		},
	})
	// optimizer-state.json: two candidates, one selected.
	writeJSONFile(t, filepath.Join(dir, "optimizer-state.json"), map[string]interface{}{
		"updated_at": time.Now().UTC(), "enabled": true, "interface": "wlan0",
		"selected": "nycmesh-1234", "selected_ssid": "NYC Mesh — node-1234",
		"decision": "selected", "candidates": []map[string]interface{}{
			{"id": "nycmesh-1234", "ssid": "NYC Mesh — node-1234", "kind": "nycmesh", "up": true,
				"signal_dbm": -55, "latency_ms": 25, "loss_pct": 1, "bandwidth_kbps": 25000,
				"portal": "none", "score": 78.0, "eligible": true},
			{"id": "linknyc", "ssid": "LinkNYC", "kind": "linknyc", "up": true,
				"signal_dbm": -60, "latency_ms": 30, "loss_pct": 2, "bandwidth_kbps": 20000,
				"portal": "present", "score": 90.0, "eligible": false, "reason": "portal present"},
		},
	})
	// deadmesh-state.json: inactive. ha-state.json: gn-01 MASTER.
	writeJSONFile(t, filepath.Join(dir, "deadmesh-state.json"), map[string]interface{}{
		"listening": "127.0.0.1:1080", "active": false, "active_tier": "",
	})
	writeJSONFile(t, filepath.Join(dir, "ha-state.json"), haState{
		Node: "gn-01", State: "MASTER", VirtualIP: "10.20.0.1", TS: time.Now().UTC(),
	})
	// alerts.json: one firing alert.
	writeJSONFile(t, filepath.Join(dir, "alerts.json"), map[string]interface{}{
		"updated_at": time.Now().UTC(),
		"firing": []map[string]interface{}{
			{"alert": "UplinkTierDown", "severity": "warning", "since": time.Now().UTC().Format(time.RFC3339), "detail": "P2 down"},
		},
	})
	// Mesh peers: one peer file the mesh loader reads (State shape:
	// observer + batman[] + reticulum[]).
	writeJSONFile(t, filepath.Join(dir, "mesh-peers.json"), map[string]interface{}{
		"observer": "mbn-01",
		"batman": []map[string]interface{}{
			{"node_id": "mbn-02", "transport": "halow", "next_hop": "mbn-02", "tq": 255,
				"hops": 0, "direct": true, "gateway_advertised": false, "source": "batman",
				"last_seen": time.Now().UTC().Format(time.RFC3339)},
		},
	})

	out := collectMetrics(dir, nil)
	for _, want := range []string{
		`ngpfi_uplink_healthy{tier="P1"} 1`,
		`ngpfi_uplink_healthy{tier="P2"} 0`,
		`ngpfi_uplink_healthy{tier="P4"} 1`,
		`ngpfi_uplink_active{tier="P1"} 1`,
		`ngpfi_uplink_active{tier="P2"} 0`,
		`ngpfi_uplink_latency_ms{tier="P1"} 25`,
		`ngpfi_uplink_transitions_total 3`,
		`ngpfi_p1_source_info{source="nycwifi"} 1`,
		`ngpfi_p1_source_info{source="depin"} 0`,
		`ngpfi_optimizer_score{network="nycmesh-1234",ssid="NYC Mesh — node-1234",kind="nycmesh"} 78.0`,
		// Ineligible (portal present) reports 0, not its raw 90.
		`ngpfi_optimizer_score{network="linknyc",ssid="LinkNYC",kind="linknyc"} 0.0`,
		`ngpfi_optimizer_selected{network="nycmesh-1234",ssid="NYC Mesh — node-1234"} 1`,
		`ngpfi_optimizer_selected{network="linknyc",ssid="LinkNYC"} 0`,
		`ngpfi_optimizer_candidates 2`,
		`ngpfi_optimizer_enabled 1`,
		`ngpfi_mesh_peers 1`,
		`ngpfi_mesh_peer_tq{node="mbn-02"} 255`,
		`ngpfi_deadmesh_active 0`,
		`ngpfi_ha_master{node="gn-01",state="MASTER"} 1`,
		`ngpfi_alerts_firing{alert="UplinkTierDown",severity="warning"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics missing %q:\n%s", want, out)
		}
	}
	// P2 latency -1 is omitted, never emitted as a sample.
	if strings.Contains(out, `ngpfi_uplink_latency_ms{tier="P2"}`) {
		t.Error("latency -1 sample must be omitted, not emitted")
	}
	// No DTN series here — those come from Store.MetricsText.
	if strings.Contains(out, "dtn_queue_depth") {
		t.Error("collectMetrics must not emit DTN series (Store.MetricsText owns them)")
	}
}

func TestCollectMetricsEmptyDir(t *testing.T) {
	dir := t.TempDir()
	out := collectMetrics(dir, nil)
	// No state files: no uplink/optimizer series, mesh 0, deadmesh 0,
	// no HA master series (never a fake 0), no alerts.
	if strings.Contains(out, "ngpfi_uplink_healthy") {
		t.Error("empty dir must not emit uplink series")
	}
	if !strings.Contains(out, "ngpfi_mesh_peers 0") {
		t.Error("empty dir must emit ngpfi_mesh_peers 0")
	}
	if !strings.Contains(out, "ngpfi_deadmesh_active 0") {
		t.Error("empty dir must emit ngpfi_deadmesh_active 0")
	}
	if strings.Contains(out, "ngpfi_ha_master") {
		t.Error("missing ha-state.json must omit the HA series, never a fake 0")
	}
	if strings.Contains(out, "ngpfi_alerts_firing") {
		t.Error("missing alerts.json must omit alert series")
	}
}
