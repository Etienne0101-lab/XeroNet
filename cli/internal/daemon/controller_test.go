package daemon

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ngpfi/cli/internal/controller"
)

func testLogger() *log.Logger {
	return log.New(io.Discard, "", 0)
}

func writeProbeState(t *testing.T, dir string, active string, tiers map[string]string) {
	t.Helper()
	m := map[string]interface{}{}
	for tier, health := range tiers {
		m[tier] = map[string]interface{}{"health": health, "latency_ms": 20}
	}
	writeJSONFile(t, filepath.Join(dir, "probe-state.json"), map[string]interface{}{
		"updated_at": time.Now().UTC().Format(time.RFC3339), "active": active, "p1_source": "depin",
		"transitions": 1, "dtn_enabled": false, "tiers": m,
	})
}

func TestControllerLoopFiresAndClears(t *testing.T) {
	dir := t.TempDir()
	lg := testLogger()
	loop := newControllerLoop()
	cfg := Config{StateDir: dir}
	// P1 down (P2/P3 down, P4 up, active P4): UplinkTierDown is true
	// but its 90s `for` has not elapsed — pending, not firing.
	writeProbeState(t, dir, "P4", map[string]string{"P1": "down", "P2": "down", "P3": "down", "P4": "up"})
	loop.tick(cfg, lg, nil)
	firing, err := controller.ReadAlerts(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(firing) != 0 {
		t.Fatalf("pending alert written as firing: %v", firing)
	}
	// Fast-forward the first-seen clock past the 90s duration.
	loop.firstSeen["UplinkTierDown"] = time.Now().UTC().Add(-2 * time.Minute)
	loop.tick(cfg, lg, nil)
	firing, err = controller.ReadAlerts(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(firing) != 1 || firing[0].Alert != "UplinkTierDown" {
		t.Fatalf("firing = %v, want [UplinkTierDown]", firing)
	}
	// ngpfi.log carries the l6-controller firing line.
	logData, _ := os.ReadFile(filepath.Join(dir, "ngpfi.log"))
	if !strings.Contains(string(logData), `"layer":"l6-controller"`) || !strings.Contains(string(logData), "alert-firing") {
		t.Errorf("ngpfi.log missing the l6-controller firing line:\n%s", logData)
	}
	// Recovery: P1 up again — the alert clears on the next tick.
	writeProbeState(t, dir, "P1", map[string]string{"P1": "up", "P2": "down", "P3": "down", "P4": "up"})
	loop.tick(cfg, lg, nil)
	firing, err = controller.ReadAlerts(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(firing) != 0 {
		t.Fatalf("firing after recovery = %v, want []", firing)
	}
	logData, _ = os.ReadFile(filepath.Join(dir, "ngpfi.log"))
	if !strings.Contains(string(logData), "alert-cleared") {
		t.Errorf("ngpfi.log missing the alert-cleared line:\n%s", logData)
	}
}

func TestControllerLoopHAPromotion(t *testing.T) {
	dir := t.TempDir()
	lg := testLogger()
	loop := newControllerLoop()
	cfg := Config{StateDir: dir}
	writeProbeState(t, dir, "P1", map[string]string{"P1": "up", "P2": "up", "P3": "up", "P4": "up"})
	writeJSONFile(t, filepath.Join(dir, "ha-state.json"), map[string]interface{}{
		"node": "gn-01", "state": "MASTER", "virtual_ip": "10.20.0.1",
		"ts": time.Now().UTC().Format(time.RFC3339),
	})
	loop.tick(cfg, lg, nil)
	// First sighting: no previous HA state, so no promotion.
	if firing, _ := controller.ReadAlerts(dir); len(firing) != 0 {
		t.Fatalf("first HA sighting fired %v, want none", firing)
	}
	// Master changes to gn-02: HAPromotion fires immediately (for 0s).
	writeJSONFile(t, filepath.Join(dir, "ha-state.json"), map[string]interface{}{
		"node": "gn-02", "state": "MASTER", "virtual_ip": "10.20.0.1",
		"ts": time.Now().UTC().Format(time.RFC3339),
	})
	loop.tick(cfg, lg, nil)
	firing, err := controller.ReadAlerts(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(firing) != 1 || firing[0].Alert != "HAPromotion" {
		t.Fatalf("firing = %v, want [HAPromotion]", firing)
	}
}

func TestControllerLoopWebhookOnChange(t *testing.T) {
	dir := t.TempDir()
	lg := testLogger()
	var posts [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		posts = append(posts, body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	t.Setenv("NGPFI_ALERT_WEBHOOK", srv.URL)
	loop := newControllerLoop()
	cfg := Config{StateDir: dir}
	// All tiers down: AllUplinksDown + UplinkTierDown pending first.
	writeProbeState(t, dir, "P4", map[string]string{"P1": "down", "P2": "down", "P3": "down", "P4": "down"})
	loop.tick(cfg, lg, nil)
	if len(posts) != 0 {
		t.Fatalf("webhook posted for pending (non-firing) alerts: %d posts", len(posts))
	}
	// Fast-forward past the durations: both fire, one webhook POST
	// with the alerts.json content.
	loop.firstSeen["UplinkTierDown"] = time.Now().UTC().Add(-2 * time.Minute)
	loop.firstSeen["AllUplinksDown"] = time.Now().UTC().Add(-2 * time.Minute)
	loop.tick(cfg, lg, nil)
	if len(posts) != 1 {
		t.Fatalf("webhook posts = %d, want 1", len(posts))
	}
	var body struct {
		Firing []controller.FiringAlert `json:"firing"`
	}
	if err := json.Unmarshal(posts[0], &body); err != nil {
		t.Fatalf("webhook body is not alerts.json: %v", err)
	}
	if len(body.Firing) != 2 {
		t.Errorf("webhook firing = %d, want 2", len(body.Firing))
	}
	// No change on the next tick: no second POST.
	loop.tick(cfg, lg, nil)
	if len(posts) != 1 {
		t.Errorf("webhook posts after an unchanged tick = %d, want 1", len(posts))
	}
}

// Phase 6 (ADR-033): NGPFI_ALERT_WEBHOOK_TOKEN is sent as an
// Authorization: Bearer header on webhook POSTs; without it, no
// Authorization header is sent at all (never an empty one).
func TestControllerLoopWebhookBearerToken(t *testing.T) {
	dir := t.TempDir()
	lg := testLogger()
	var authHeaders []string
	var posts [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		body, _ := io.ReadAll(r.Body)
		posts = append(posts, body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	t.Setenv("NGPFI_ALERT_WEBHOOK", srv.URL)
	t.Setenv("NGPFI_ALERT_WEBHOOK_TOKEN", "webhook-secret")
	loop := newControllerLoop()
	cfg := Config{StateDir: dir}
	writeProbeState(t, dir, "P4", map[string]string{"P1": "down", "P2": "down", "P3": "down", "P4": "down"})
	loop.firstSeen["UplinkTierDown"] = time.Now().UTC().Add(-2 * time.Minute)
	loop.firstSeen["AllUplinksDown"] = time.Now().UTC().Add(-2 * time.Minute)
	loop.tick(cfg, lg, nil)
	if len(posts) != 1 {
		t.Fatalf("webhook posts = %d, want 1", len(posts))
	}
	if len(authHeaders) != 1 || authHeaders[0] != "Bearer webhook-secret" {
		t.Fatalf("webhook Authorization = %v, want [Bearer webhook-secret]", authHeaders)
	}
}
