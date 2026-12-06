package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"ngpfi/cli/internal/config"
	"ngpfi/cli/internal/dtn"
)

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

func newTestServer(t *testing.T, dir string, cfg *config.Config, ctrl bool) *httptest.Server {
	t.Helper()
	srv := New(dir, cfg, ctrl, "gn-01", 30*time.Second)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func getEnv(t *testing.T, ts *httptest.Server, path string) (int, map[string]interface{}) {
	t.Helper()
	resp, err := http.Get(ts.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var env map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		t.Fatalf("GET %s: bad JSON: %v", path, err)
	}
	return resp.StatusCode, env
}

func data(t *testing.T, env map[string]interface{}) map[string]interface{} {
	t.Helper()
	d, ok := env["data"].(map[string]interface{})
	if !ok {
		t.Fatalf("envelope has no data object: %v", env)
	}
	return d
}

func TestVersionAndReadOnlyRows(t *testing.T) {
	dir := t.TempDir()
	cfg, _, err := config.Load("../../../tests/fixtures/valid/full-five-node.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// A log file with 60 lines: the API tail is the last 50.
	var logLines []string
	for i := 0; i < 60; i++ {
		layer := "l4-uplink"
		if i%2 == 0 {
			layer = "l6-controller"
		}
		logLines = append(logLines, "2026-12-06T00:00:00Z layer="+layer+" line "+strconv.Itoa(i))
	}
	if err := os.WriteFile(filepath.Join(dir, "ngpfi.log"), []byte(strings.Join(logLines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ts := newTestServer(t, dir, cfg, true)
	code, env := getEnv(t, ts, "/api/v1/version")
	if code != 200 || env["status"] != "ok" {
		t.Fatalf("version: %d %v", code, env)
	}
	d := data(t, env)
	if d["version"] == nil || d["version"] == "" {
		t.Errorf("version data missing version: %v", d)
	}
	if d["go"] == nil || d["os"] == nil || d["arch"] == nil {
		t.Errorf("version data missing go/os/arch: %v", d)
	}
	// Phase 6 (ADR-032): services list, logs tail, doctor are
	// implemented read-only rows now.
	code, env = getEnv(t, ts, "/api/v1/services")
	if code != 200 || env["status"] != "ok" {
		t.Fatalf("services: %d %v, want 200 ok", code, env)
	}
	svcs, ok := data(t, env)["services"].([]interface{})
	if !ok || len(svcs) != 2 {
		t.Fatalf("services = %v, want the 2 configured edge services", data(t, env)["services"])
	}
	code, env = getEnv(t, ts, "/api/v1/logs")
	if code != 200 || env["status"] != "ok" {
		t.Fatalf("logs: %d %v, want 200 ok", code, env)
	}
	lines, ok := data(t, env)["lines"].([]interface{})
	if !ok || len(lines) != 50 {
		t.Fatalf("logs lines = %d, want the last 50 of 60", len(lines))
	}
	code, env = getEnv(t, ts, "/api/v1/logs?layer=l6-controller")
	if code != 200 {
		t.Fatalf("logs?layer: %d %v", code, env)
	}
	lines, _ = data(t, env)["lines"].([]interface{})
	for _, l := range lines {
		if !strings.Contains(l.(string), "l6-controller") {
			t.Fatalf("logs?layer returned an unfiltered line: %q", l)
		}
	}
	code, env = getEnv(t, ts, "/api/v1/doctor")
	if code != 200 || (env["status"] != "ok" && env["status"] != "degraded") {
		t.Fatalf("doctor: %d %v, want 200 ok|degraded", code, env)
	}
	if data(t, env)["checks"] == nil {
		t.Fatalf("doctor data has no checks: %v", env)
	}
	// Service mutations stay CLI-only: POST start answers 404 with
	// the envelope, never a stub 200.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/services/homedroid/start", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var penv map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&penv); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 404 || penv["status"] != "error" {
		t.Errorf("POST services start: %d %v, want 404 error envelope", resp.StatusCode, penv)
	}
	// Unknown API path: the mux's bare 404 (no envelope) is fine —
	// only the documented rows carry the envelope.
}

// TestRequireToken (ADR-031): with a token configured, every API
// endpoint except GET /api/v1/health and GET /api/v1/openapi.yaml
// requires Authorization: Bearer <token>; without a token configured
// the middleware passes everything through.
func TestRequireToken(t *testing.T) {
	dir := t.TempDir()
	srv := New(dir, nil, false, "gn-01", 30*time.Second)
	srv.Token = "s3cret-token"
	ts := httptest.NewServer(RequireToken(srv.Token, srv.Handler()))
	t.Cleanup(ts.Close)
	get := func(path, token string) int {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if code := get("/api/v1/health", ""); code != 200 {
		t.Errorf("health without token: %d, want 200 (probe exemption)", code)
	}
	if code := get("/api/v1/openapi.yaml", ""); code != 200 {
		t.Errorf("openapi.yaml without token: %d, want 200 (public spec)", code)
	}
	if code := get("/api/v1/version", ""); code != 401 {
		t.Errorf("version without token: %d, want 401", code)
	}
	if code := get("/api/v1/version", "wrong"); code != 401 {
		t.Errorf("version with wrong token: %d, want 401", code)
	}
	if code := get("/api/v1/version", "s3cret-token"); code != 200 {
		t.Errorf("version with right token: %d, want 200", code)
	}
	if code := get("/api/v1/uplink/status", "s3cret-token"); code != 200 {
		t.Errorf("uplink/status with right token: %d, want 200", code)
	}
	// No token configured: everything passes through.
	open := New(dir, nil, false, "gn-01", 30*time.Second)
	ts2 := httptest.NewServer(RequireToken(open.Token, open.Handler()))
	t.Cleanup(ts2.Close)
	resp, err := http.Get(ts2.URL + "/api/v1/version")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("version with no token configured: %d, want 200", resp.StatusCode)
	}
}

func TestHealthAndInventory(t *testing.T) {
	dir := t.TempDir()
	// From cli/internal/api the fixtures live four levels up.
	cfg, _, err := config.Load("../../../tests/fixtures/valid/full-five-node.yaml")
	if err != nil {
		t.Fatal(err)
	}
	writeJSON(t, dir, "probe-state.json", map[string]interface{}{
		"updated_at": time.Now().UTC().Format(time.RFC3339), "active": "P1", "p1_source": "depin",
		"transitions": 1, "dtn_enabled": false,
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
	ts := newTestServer(t, dir, cfg, true)
	// Health: gn-01 ok, mbn-01 ok (mesh), rest unreachable → degraded.
	code, env := getEnv(t, ts, "/api/v1/health")
	if code != 200 || env["status"] != "degraded" {
		t.Fatalf("health: %d %v", code, env)
	}
	d := data(t, env)
	nodes, ok := d["nodes"].([]interface{})
	if !ok || len(nodes) != 5 {
		t.Fatalf("health nodes = %v, want 5", d["nodes"])
	}
	byID := map[string]map[string]interface{}{}
	for _, n := range nodes {
		m := n.(map[string]interface{})
		byID[m["id"].(string)] = m
	}
	if byID["gn-01"]["state"] != "ok" || byID["mbn-01"]["state"] != "ok" || byID["en-01"]["state"] != "unreachable" {
		t.Errorf("health states wrong: %v", byID)
	}
	// Inventory: controller enabled + config loaded → 200, 5 nodes.
	code, env = getEnv(t, ts, "/api/v1/controller/inventory")
	if code != 200 || env["status"] != "ok" {
		t.Fatalf("inventory: %d %v", code, env)
	}
	if len(data(t, env)["nodes"].([]interface{})) != 5 {
		t.Errorf("inventory nodes wrong: %v", env["data"])
	}
	// Without --controller: 412.
	ts2 := newTestServer(t, dir, cfg, false)
	code, env = getEnv(t, ts2, "/api/v1/controller/inventory")
	if code != 412 {
		t.Errorf("inventory without --controller: %d, want 412", code)
	}
	// No config: 412.
	ts3 := newTestServer(t, dir, nil, true)
	code, _ = getEnv(t, ts3, "/api/v1/controller/inventory")
	if code != 412 {
		t.Errorf("inventory without config: %d, want 412", code)
	}
}

func TestUplinkStatusFailover(t *testing.T) {
	dir := t.TempDir()
	ts := newTestServer(t, dir, nil, false)
	// No state at all: degraded, empty tiers.
	code, env := getEnv(t, ts, "/api/v1/uplink/status")
	if code != 200 || env["status"] != "degraded" {
		t.Fatalf("uplink/status empty: %d %v", code, env)
	}
	// POST failover to p2: writes failover-state.json, returns the
	// transition; a subsequent GET sees P2 active via the fallback.
	resp, err := http.Post(ts.URL+"/api/v1/uplink/failover", "application/json", bytes.NewBufferString(`{"tier":"p2","sticky":false}`))
	if err != nil {
		t.Fatal(err)
	}
	var env2 map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&env2); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || env2["status"] != "ok" {
		t.Fatalf("failover POST: %d %v", resp.StatusCode, env2)
	}
	if data(t, env2)["active"] != "P2" {
		t.Errorf("failover active = %v, want P2", data(t, env2)["active"])
	}
	if _, err := os.Stat(filepath.Join(dir, "failover-state.json")); err != nil {
		t.Errorf("failover-state.json not written: %v", err)
	}
	code, env = getEnv(t, ts, "/api/v1/uplink/status")
	if data(t, env)["active"] != "P2" {
		t.Errorf("uplink/status after failover active = %v, want P2", data(t, env)["active"])
	}
	// Invalid tier → 422.
	resp, err = http.Post(ts.URL+"/api/v1/uplink/failover", "application/json", bytes.NewBufferString(`{"tier":"p9"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 422 {
		t.Errorf("invalid tier POST: %d, want 422", resp.StatusCode)
	}
}

func TestMeshDTNDeadmeshAlertsHA(t *testing.T) {
	dir := t.TempDir()
	// Mesh: one peer.
	writeJSON(t, dir, "mesh-peers.json", map[string]interface{}{
		"observer": "mbn-01",
		"batman": []map[string]interface{}{
			{"node_id": "mbn-02", "transport": "halow", "next_hop": "mbn-02", "tq": 240,
				"last_seen": time.Now().UTC().Format(time.RFC3339)},
		},
	})
	// DTN: two bundles via the real store.
	st, err := dtn.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Enqueue("dtn://mbn-02/msg", dtn.PriorityInteractive, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Enqueue("dtn://mbn-02/bulk", dtn.PriorityBulk, []byte("bulk-data")); err != nil {
		t.Fatal(err)
	}
	// Deadmesh: inactive state file.
	writeJSON(t, dir, "deadmesh-state.json", map[string]interface{}{
		"listening": "127.0.0.1:1080", "active": false, "active_tier": "",
		"started_at": time.Now().UTC().Format(time.RFC3339), "sessions": 0,
	})
	// Alerts: one firing.
	writeJSON(t, dir, "alerts.json", map[string]interface{}{
		"updated_at": time.Now().UTC().Format(time.RFC3339),
		"firing": []map[string]interface{}{
			{"alert": "UplinkTierDown", "severity": "warning", "since": time.Now().UTC().Format(time.RFC3339), "detail": "P1 down", "expr": "x"},
		},
	})
	// HA: gn-01 MASTER.
	writeJSON(t, dir, "ha-state.json", map[string]interface{}{
		"node": "gn-01", "state": "MASTER", "virtual_ip": "10.20.0.1",
		"ts": time.Now().UTC().Format(time.RFC3339),
	})
	ts := newTestServer(t, dir, nil, true)

	code, env := getEnv(t, ts, "/api/v1/mesh/peers")
	if code != 200 || env["status"] != "ok" {
		t.Fatalf("mesh/peers: %d %v", code, env)
	}
	if len(data(t, env)["peers"].([]interface{})) != 1 {
		t.Errorf("mesh peers = %v", env["data"])
	}
	code, env = getEnv(t, ts, "/api/v1/dtn/queue")
	if code != 200 {
		t.Fatalf("dtn/queue: %d %v", code, env)
	}
	if data(t, env)["total"] != float64(2) {
		t.Errorf("dtn total = %v, want 2", data(t, env)["total"])
	}
	// POST flush delivers both via the sink transport.
	resp, err := http.Post(ts.URL+"/api/v1/dtn/flush", "application/json", bytes.NewBufferString(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var fenv map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&fenv); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || data(t, fenv)["flushed"] != float64(2) {
		t.Fatalf("dtn/flush: %d %v", resp.StatusCode, fenv)
	}
	code, env = getEnv(t, ts, "/api/v1/dtn/queue")
	if data(t, env)["total"] != float64(0) {
		t.Errorf("dtn total after flush = %v, want 0", data(t, env)["total"])
	}
	code, env = getEnv(t, ts, "/api/v1/deadmesh/status")
	if code != 200 || data(t, env)["active"] != false {
		t.Fatalf("deadmesh/status: %d %v", code, env)
	}
	code, env = getEnv(t, ts, "/api/v1/alerts")
	if code != 200 || len(data(t, env)["firing"].([]interface{})) != 1 {
		t.Fatalf("alerts: %d %v", code, env)
	}
	code, env = getEnv(t, ts, "/api/v1/ha/status")
	if code != 200 || data(t, env)["state"] != "MASTER" {
		t.Fatalf("ha/status: %d %v", code, env)
	}
	// Missing files: degraded shapes, still 200.
	dir2 := t.TempDir()
	ts2 := newTestServer(t, dir2, nil, false)
	for _, p := range []string{"/api/v1/mesh/peers", "/api/v1/deadmesh/status", "/api/v1/alerts", "/api/v1/ha/status", "/api/v1/optimizer/status"} {
		code, env := getEnv(t, ts2, p)
		if code != 200 || env["status"] != "degraded" {
			t.Errorf("GET %s empty: %d %v, want 200 degraded", p, code, env)
		}
	}
}

func TestOpenAPI(t *testing.T) {
	dir := t.TempDir()
	ts := newTestServer(t, dir, nil, false)
	resp, err := http.Get(ts.URL + "/api/v1/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("openapi.yaml: %d", resp.StatusCode)
	}
	body := new(bytes.Buffer)
	if _, err := body.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"/api/v1/version", "/api/v1/health", "/api/v1/uplink/failover", "/api/v1/dtn/flush", "/api/v1/controller/inventory", "/api/v1/ha/status", "/api/v1/services", "/api/v1/logs", "/api/v1/doctor", "bearerAuth"} {
		if !strings.Contains(body.String(), want) {
			t.Errorf("openapi.yaml missing %q", want)
		}
	}
	// The embedded spec is byte-identical to docs/api/openapi.yaml.
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := os.ReadFile(filepath.Join(root, "docs", "api", "openapi.yaml"))
	if err != nil {
		t.Fatalf("docs/api/openapi.yaml missing: %v", err)
	}
	if !bytes.Equal(body.Bytes(), doc) {
		t.Error("embedded openapi.yaml differs from docs/api/openapi.yaml (edit both, or neither)")
	}
}
