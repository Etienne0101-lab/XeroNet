package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ngpfi/cli/internal/deadmesh"
	"ngpfi/cli/internal/dtn"
	"ngpfi/cli/internal/failover"
	"ngpfi/cli/internal/optimizer"
	"ngpfi/cli/internal/prober"
	"ngpfi/cli/internal/routing"
)

// scriptedProber returns canned results per tier; each Probe call for a
// tier consumes the next entry (then repeats the last).
type scriptedProber struct {
	script map[failover.Tier][]bool
	calls  map[failover.Tier]int
	last   map[failover.Tier]prober.Options
}

func (p *scriptedProber) Probe(ctx context.Context, tier failover.Tier, opts prober.Options) (prober.Result, error) {
	if p.calls == nil {
		p.calls = map[failover.Tier]int{}
		p.last = map[failover.Tier]prober.Options{}
	}
	p.last[tier] = opts
	seq := p.script[tier]
	i := p.calls[tier]
	p.calls[tier]++
	ok := true
	if len(seq) > 0 {
		if i < len(seq) {
			ok = seq[i]
		} else {
			ok = seq[len(seq)-1]
		}
	}
	return prober.Result{Tier: tier, OK: ok, LatencyMs: 10, Detail: "scripted", At: time.Now()}, nil
}

type scriptedScanner struct {
	cands    []optimizer.Candidate
	attached string
	attaches []string
}

func (s *scriptedScanner) Name() string { return "scripted" }
func (s *scriptedScanner) Scan(ctx context.Context) ([]optimizer.Candidate, error) {
	out := make([]optimizer.Candidate, len(s.cands))
	copy(out, s.cands)
	for i := range out {
		out[i].Attached = out[i].ID == s.attached
	}
	return out, nil
}
func (s *scriptedScanner) Attach(ctx context.Context, id string) error {
	s.attached = id
	s.attaches = append(s.attaches, id)
	return nil
}
func (s *scriptedScanner) Detach(ctx context.Context, id string) error {
	s.attached = ""
	return nil
}
func (s *scriptedScanner) PortalState(ctx context.Context, id string) (optimizer.PortalState, error) {
	for _, c := range s.cands {
		if c.ID == id {
			return c.Portal, nil
		}
	}
	return "", nil
}
func (s *scriptedScanner) ClearPortal(ctx context.Context, id string) error { return nil }

func testConfig(t *testing.T, dir, yaml string) string {
	t.Helper()
	p := filepath.Join(dir, "ngpfi.yaml")
	if err := os.WriteFile(p, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

const gwConfig = `version: 1
network:
  mesh_subnet: 10.20.0.0/16
  client_pool: 10.20.10.0/24
  service_subnet: 10.20.20.0/24
  mgmt_subnet: 10.20.99.0/24
  dns: {local_domain: mesh.local, upstream: [system]}
nodes:
  - id: gn-01
    role: gateway
    hardware: legacy-pc
    uplinks: [depin, tvws, cellular, lora]
    interfaces: {wan: eth0, lan: eth1, mesh: eth2, mgmt: eth3, wlan: wlan0}
uplink:
  failover: strict-priority
  probe_interval_s: 30
  down_threshold: 3
  up_threshold: 5
  dtn_on_p4: true
  providers:
    depin: {adapter: mock}
    tvws: {adapter: mock}
    cellular: {adapter: mock, interface: wwan0}
    lora: {adapter: mock, device: /dev/ttyUSB0}
security:
  reticulum: {enabled: true, identity_path: /var/lib/ngpfi/reticulum}
  firewall_default: deny
power: {mode: none}
`

const gwConfigOptimizer = `version: 1
network:
  mesh_subnet: 10.20.0.0/16
  client_pool: 10.20.10.0/24
  service_subnet: 10.20.20.0/24
  mgmt_subnet: 10.20.99.0/24
  dns: {local_domain: mesh.local, upstream: [system]}
nodes:
  - id: gn-01
    role: gateway
    hardware: legacy-pc
    uplinks: [depin, tvws, cellular, lora]
    interfaces: {wan: eth0, lan: eth1, mesh: eth2, mgmt: eth3, wlan: wlan0}
uplink:
  failover: strict-priority
  probe_interval_s: 30
  down_threshold: 3
  up_threshold: 5
  dtn_on_p4: true
  optimizer: {enabled: true, wifi_interface: wlan0}
  providers:
    depin: {adapter: mock}
    tvws: {adapter: mock}
    cellular: {adapter: mock, interface: wwan0}
    lora: {adapter: mock, device: /dev/ttyUSB0}
security:
  reticulum: {enabled: true, identity_path: /var/lib/ngpfi/reticulum}
  firewall_default: deny
power: {mode: none}
`

func runDaemon(t *testing.T, cfg Config) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if cfg.Logger == nil {
		cfg.Logger = log.New(io.Discard, "", 0)
	}
	if err := Run(ctx, cfg); err != nil {
		t.Fatalf("daemon Run failed: %v", err)
	}
}

func readProbeState(t *testing.T, dir string) ProbeState {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "probe-state.json"))
	if err != nil {
		t.Fatalf("probe-state.json missing: %v", err)
	}
	var ps ProbeState
	if err := json.Unmarshal(data, &ps); err != nil {
		t.Fatalf("probe-state.json corrupt: %v", err)
	}
	return ps
}

// Full cascade P1->P2->P3->P4 with DTN flag, then recovery with
// hysteresis, driven by the scripted prober at 10 ms intervals.
func TestDaemonCascadeAndRecovery(t *testing.T) {
	dir := t.TempDir()
	cfgPath := testConfig(t, dir, gwConfig)
	// Deterministic script, one entry per cycle: P1 fails after the
	// first 3 good probes; P2 fails after 6; P3 fails after 9; P1
	// recovers after 15 (5 good probes -> preempt, R4).
	script := map[failover.Tier][]bool{
		failover.P1: {true, true, true, false, false, false, false, false, false, false, false, false, false, false, false, true, true, true, true, true, true},
		failover.P2: {true, true, true, true, true, true, false, false, false, false, false, false, false, false, false, false, false, false, false, false, false},
		failover.P3: {true, true, true, true, true, true, true, true, true, false, false, false, false, false, false, false, false, false, false, false, false},
		failover.P4: {true},
	}
	p := &scriptedProber{script: script}
	rt := &routing.ModelDriver{StateDir: dir}
	runDaemon(t, Config{
		StateDir: dir, ConfigPath: cfgPath,
		ProbeInterval: 10 * time.Millisecond,
		Prober:        p, Routing: rt,
		MaxCycles: 21,
		TierInterfaces: map[failover.Tier]string{
			failover.P1: "eth0", failover.P2: "eth0", failover.P3: "wwan0", failover.P4: "",
		},
	})
	ps := readProbeState(t, dir)
	if ps.Active != "P1" {
		t.Fatalf("expected recovery to P1, got active=%s transitions=%d", ps.Active, ps.Transitions)
	}
	if ps.Transitions != 4 {
		t.Fatalf("expected 4 transitions (P1->P2->P3->P4->P1), got %d", ps.Transitions)
	}
	if ps.DTNEnabled {
		t.Fatal("DTN must be disabled after leaving P4")
	}
	if _, err := os.Stat(filepath.Join(dir, "dtn-enabled")); !os.IsNotExist(err) {
		t.Fatal("dtn-enabled marker must be removed after leaving P4")
	}
	// The routing model ends on P1/eth0.
	tier, iface, table, mark := rt.Current()
	if tier != failover.P1 || iface != "eth0" || table != "depin" || mark != "0x1" {
		t.Fatalf("routing model = %v %q %q %q, want P1 eth0 depin 0x1", tier, iface, table, mark)
	}
	// The event log records every switch.
	logData, err := os.ReadFile(filepath.Join(dir, "ngpfi.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(logData), `"event":"switch-to"`) != 4 {
		t.Fatalf("expected 4 switch-to events in ngpfi.log, got:\n%s", logData)
	}
	if !strings.Contains(string(logData), `"event":"dtn-enabled"`) || !strings.Contains(string(logData), `"event":"dtn-disabled"`) {
		t.Fatalf("ngpfi.log missing DTN events:\n%s", logData)
	}
}

// DTN marker is present exactly while on P4.
func TestDaemonDTNMarkerOnP4(t *testing.T) {
	dir := t.TempDir()
	cfgPath := testConfig(t, dir, gwConfig)
	script := map[failover.Tier][]bool{
		failover.P1: {true, true, true, false, false, false},
		failover.P2: {true, true, true, true, true, true, false, false, false},
		failover.P3: {true, true, true, true, true, true, true, true, true, false, false, false},
		failover.P4: {true},
	}
	p := &scriptedProber{script: script}
	rt := &routing.ModelDriver{StateDir: dir}
	runDaemon(t, Config{
		StateDir: dir, ConfigPath: cfgPath,
		ProbeInterval: 10 * time.Millisecond,
		Prober:        p, Routing: rt, MaxCycles: 12,
	})
	ps := readProbeState(t, dir)
	if ps.Active != "P4" || !ps.DTNEnabled {
		t.Fatalf("expected P4 + DTN on, got %+v", ps)
	}
	if _, err := os.Stat(filepath.Join(dir, "dtn-enabled")); err != nil {
		t.Fatal("dtn-enabled marker must exist while on P4")
	}
}

// Phase 4 (ADR-019/021/022): DTN flush + deadmesh lifecycle through a
// real P4 entry and recovery, driven by the scripted prober at 10 ms
// intervals. Bundles are enqueued while the daemon is on P4 (from a
// second store handle, as the CLI would); on recovery to P1 the
// daemon flushes them in priority order, drains and stops the bridge,
// and the /metrics endpoint reports the depths and counters.
func TestDaemonDTNFlushAndDeadmesh(t *testing.T) {
	dir := t.TempDir()
	cfgPath := testConfig(t, dir, gwConfig)
	// 30 cycles: P1 up 0-2, down 3-16, up 17-29; P2 up 0-5, down 6-29;
	// P3 up 0-8, down 9-29; P4 always up. P4 entry at cycle 11,
	// recovery to P1 at cycle 21 (5 consecutive P1 OKs).
	p1 := append(append([]bool{true, true, true},
		make([]bool, 14)...), // false x14 (cycles 3-16)
		[]bool{true, true, true, true, true, true, true, true, true, true, true, true, true}...)
	p2 := append([]bool{true, true, true, true, true, true}, make([]bool, 24)...)
	p3 := append([]bool{true, true, true, true, true, true, true, true, true}, make([]bool, 21)...)
	script := map[failover.Tier][]bool{
		failover.P1: p1,
		failover.P2: p2,
		failover.P3: p3,
		failover.P4: {true},
	}
	p := &scriptedProber{script: script}
	rt := &routing.ModelDriver{StateDir: dir}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{
			StateDir: dir, ConfigPath: cfgPath,
			ProbeInterval: 10 * time.Millisecond,
			// 300 cycles: the daemon must still be alive (and its
			// /metrics endpoint up) while the test polls for the
			// flush. The 30-entry scripts repeat their last value
			// after cycle 29, so the daemon stays on P1.
			Prober:        p, Routing: rt, MaxCycles: 300,
			Logger:          log.New(io.Discard, "", 0),
			MetricsAddr:     "127.0.0.1:0",
			DeadmeshListen:  "127.0.0.1:0",
			DTNFlushInterval: 60 * time.Second,
		})
	}()

	// Wait for P4 entry (dtn-enabled marker).
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "dtn-enabled")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for dtn-enabled (P4 entry)")
		}
		time.Sleep(25 * time.Millisecond)
	}
	// The deadmesh bridge must be up while on P4 (ephemeral port).
	dstate, err := deadmesh.ReadState(dir)
	if err != nil || !dstate.Active || dstate.ActiveTier != "P4" || dstate.Listening == "" {
		t.Fatalf("deadmesh state on P4 = %+v, err %v", dstate, err)
	}
	if conn, err := net.DialTimeout("tcp", dstate.Listening, 2*time.Second); err != nil {
		t.Fatalf("deadmesh bridge %s not connectable: %v", dstate.Listening, err)
	} else {
		// SOCKS5 greeting must get a no-auth reply.
		_, _ = conn.Write([]byte{0x05, 0x01, 0x00})
		resp := make([]byte, 2)
		if _, err := io.ReadFull(conn, resp); err != nil || resp[0] != 0x05 || resp[1] != 0x00 {
			t.Fatalf("deadmesh greeting reply = %v, err %v", resp, err)
		}
		_ = conn.Close()
	}
	// /metrics must be up (ephemeral port in metrics-addr).
	metricsAddr := ""
	for i := 0; i < 40; i++ {
		if raw, err := os.ReadFile(filepath.Join(dir, "metrics-addr")); err == nil {
			metricsAddr = strings.TrimSpace(string(raw))
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if metricsAddr == "" {
		t.Fatal("metrics-addr not written")
	}
	metrics := func() string {
		resp, err := http.Get("http://" + metricsAddr + "/metrics")
		if err != nil {
			t.Fatalf("GET /metrics failed: %v", err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}
	// Enqueue three bundles while on P4 (CLI-style, second handle).
	cliStore, err := dtn.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cliStore.Enqueue("ngpfi://node-42/inbox", dtn.PriorityBulk, []byte("bulk-one")); err != nil {
		t.Fatal(err)
	}
	if _, err := cliStore.Enqueue("ngpfi://node-42/inbox", dtn.PriorityBackground, []byte("bg-one")); err != nil {
		t.Fatal(err)
	}
	if _, err := cliStore.Enqueue("ngpfi://node-42/inbox", dtn.PriorityInteractive, []byte("hi")); err != nil {
		t.Fatal(err)
	}
	m := metrics()
	for _, want := range []string{
		`dtn_queue_depth{class="interactive"} 1`,
		`dtn_queue_depth{class="bulk"} 1`,
		`dtn_queue_depth{class="background"} 1`,
		"dtn_bundles_enqueued_total 3",
	} {
		if !strings.Contains(m, want) {
			t.Fatalf("/metrics missing %q:\n%s", want, m)
		}
	}

	// Poll /metrics (while the daemon is still alive) until the
	// flush lands: flushed_total 3 proves the recovery flush ran.
	flushed := false
	for i := 0; i < 100; i++ {
		if strings.Contains(metrics(), "dtn_bundles_flushed_total 3") {
			flushed = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !flushed {
		t.Fatalf("/metrics never reported flushed_total 3 (last body):\n%s", metrics())
	}

	// Wait for the daemon to finish (recovery + flush + stop).
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("daemon Run failed: %v", err)
		}
	case <-time.After(25 * time.Second):
		t.Fatal("daemon did not finish")
	}
	// P4 left: marker gone, bridge drained and inactive, queue empty,
	// all three bundles delivered in priority order.
	if _, err := os.Stat(filepath.Join(dir, "dtn-enabled")); !os.IsNotExist(err) {
		t.Error("dtn-enabled marker still present after recovery")
	}
	dstate, err = deadmesh.ReadState(dir)
	if err != nil || dstate.Active {
		t.Errorf("deadmesh state after recovery = %+v, err %v (want inactive)", dstate, err)
	}
	st, err := dtn.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	list, err := st.List()
	if err != nil || len(list) != 0 {
		t.Fatalf("queue after recovery = %v, err %v (want empty)", list, err)
	}
	dels, err := st.Deliveries()
	if err != nil || len(dels) != 3 {
		t.Fatalf("deliveries = %v, err %v (want 3)", dels, err)
	}
	// Flush order: interactive (b-000003), bulk (b-000001), background (b-000002).
	wantOrder := []string{"b-000003", "b-000001", "b-000002"}
	for i, id := range wantOrder {
		if dels[i].ID != id {
			t.Errorf("delivery[%d] = %s, want %s (full: %v)", i, dels[i].ID, id, dels)
		}
	}
	ps := readProbeState(t, dir)
	if ps.Active != "P1" || ps.DTNEnabled {
		t.Fatalf("expected P1 + DTN off after recovery, got %+v", ps)
	}
}
func TestDaemonOptimizerWinsP1(t *testing.T) {
	dir := t.TempDir()
	cfgPath := testConfig(t, dir, gwConfigOptimizer)
	good := optimizer.Candidate{ID: "nycmesh-1234", SSID: "NYC Mesh — node-1234", Kind: optimizer.KindNYCMesh, Up: true,
		SignalDBm: -55, LatencyMs: 25, LossPct: 1, BandwidthKbps: 25000, Portal: optimizer.PortalNone}
	sc := &scriptedScanner{cands: []optimizer.Candidate{good}}
	p := &scriptedProber{script: map[failover.Tier][]bool{failover.P1: {true}, failover.P2: {true}, failover.P3: {true}, failover.P4: {true}}}
	rt := &routing.ModelDriver{StateDir: dir}
	runDaemon(t, Config{
		StateDir: dir, ConfigPath: cfgPath,
		ProbeInterval: 10 * time.Millisecond,
		Prober:        p, Routing: rt, Scanner: sc, MaxCycles: 3,
	})
	ps := readProbeState(t, dir)
	if ps.P1Source != "nycwifi" {
		t.Fatalf("P1 source should be nycwifi (score beats DePIN ref), got %q", ps.P1Source)
	}
	if len(sc.attaches) == 0 || sc.attaches[0] != "nycmesh-1234" {
		t.Fatalf("daemon should have attached to nycmesh-1234, attaches=%v", sc.attaches)
	}
	// The routing model records wlan0 for the P1 switch.
	if _, iface, _, _ := rt.Current(); iface != "wlan0" {
		t.Fatalf("P1 via Wi-Fi should route via wlan0, got %q", iface)
	}
	// P1 was probed via the Wi-Fi network id.
	if p.last[failover.P1].WiFiNetworkID != "nycmesh-1234" {
		t.Fatalf("P1 probe should use WiFiNetworkID nycmesh-1234, got %+v", p.last[failover.P1])
	}
}

// Optimizer: portal-present network is never selected, P1 stays on DePIN.
func TestDaemonOptimizerPortalBlocked(t *testing.T) {
	dir := t.TempDir()
	cfgPath := testConfig(t, dir, gwConfigOptimizer)
	portal := optimizer.Candidate{ID: "linknyc", SSID: "LinkNYC", Kind: optimizer.KindLinkNYC, Up: true,
		SignalDBm: -50, LatencyMs: 20, LossPct: 0, BandwidthKbps: 50000, Portal: optimizer.PortalPresent}
	sc := &scriptedScanner{cands: []optimizer.Candidate{portal}}
	p := &scriptedProber{script: map[failover.Tier][]bool{failover.P1: {true}, failover.P2: {true}, failover.P3: {true}, failover.P4: {true}}}
	rt := &routing.ModelDriver{StateDir: dir}
	runDaemon(t, Config{
		StateDir: dir, ConfigPath: cfgPath,
		ProbeInterval: 10 * time.Millisecond,
		Prober:        p, Routing: rt, Scanner: sc, MaxCycles: 3,
	})
	ps := readProbeState(t, dir)
	if ps.P1Source != "depin" {
		t.Fatalf("portal-present Wi-Fi must not win P1; P1 source = %q", ps.P1Source)
	}
	if len(sc.attaches) != 0 {
		t.Fatalf("daemon must not attach to a portal-present network, attaches=%v", sc.attaches)
	}
	data, err := os.ReadFile(filepath.Join(dir, "optimizer-state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var st optimizer.State
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatal(err)
	}
	if st.Selected != "" {
		t.Fatalf("optimizer state should select nothing, got %q", st.Selected)
	}
	if st.PortalAction == nil || st.PortalAction.NetworkID != "linknyc" || !strings.Contains(st.PortalAction.Action, "ngpfi optimizer portal-clear linknyc") {
		t.Fatalf("optimizer state must surface the portal action: %+v", st.PortalAction)
	}
	if _, iface, _, _ := rt.Current(); iface == "wlan0" {
		t.Fatal("routing must never point at wlan0 while the portal is unauthenticated")
	}
}

// Manual override written to disk between cycles is picked up live.
func TestDaemonPicksUpManualOverride(t *testing.T) {
	dir := t.TempDir()
	cfgPath := testConfig(t, dir, gwConfig)
	p := &scriptedProber{script: map[failover.Tier][]bool{failover.P1: {true}, failover.P2: {true}, failover.P3: {true}, failover.P4: {true}}}
	rt := &routing.ModelDriver{StateDir: dir}
	// Run 2 cycles, then write an override to P3, then run 2 more.
	// (Two Run calls share the state dir; the second picks up the file.)
	runDaemon(t, Config{StateDir: dir, ConfigPath: cfgPath, ProbeInterval: 10 * time.Millisecond, Prober: p, Routing: rt, MaxCycles: 2})
	st := failover.NewState()
	for _, tier := range failover.AllTiers {
		st, _ = failover.Transition(st, failover.Event{Kind: failover.ProbeOK, Tier: tier, At: time.Now()})
	}
	st, _ = failover.Transition(st, failover.Event{Kind: failover.ManualFailover, Tier: failover.P3, At: time.Now()})
	data, _ := json.MarshalIndent(st, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "failover-state.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	runDaemon(t, Config{StateDir: dir, ConfigPath: cfgPath, ProbeInterval: 10 * time.Millisecond, Prober: p, Routing: rt, MaxCycles: 2})
	ps := readProbeState(t, dir)
	if ps.Active != "P3" || ps.Override == nil || ps.Override.Tier != "P3" {
		t.Fatalf("daemon should have picked up the manual override to P3: %+v", ps)
	}
}

// Phase 6 (ADR-031): the daemon's HTTP server enforces the API token
// end to end — /api/v1/version needs Bearer <token>, /api/v1/health
// stays open as a probe, and the api-auth marker records "token"
// (never the value).
func TestDaemonAPITokenAuth(t *testing.T) {
	dir := t.TempDir()
	cfgPath := testConfig(t, dir, gwConfig)
	p := &scriptedProber{script: map[failover.Tier][]bool{
		failover.P1: {true}, failover.P2: {true}, failover.P3: {true}, failover.P4: {true},
	}}
	rt := &routing.ModelDriver{StateDir: dir}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{
			StateDir: dir, ConfigPath: cfgPath,
			ProbeInterval: 10 * time.Millisecond,
			Prober:        p, Routing: rt, MaxCycles: 1000,
			Logger:         log.New(io.Discard, "", 0),
			MetricsAddr:    "127.0.0.1:0",
			DeadmeshListen: "127.0.0.1:0",
			APIToken:       "test-token-123",
		})
	}()
	// Wait for the HTTP server (metrics-addr + api-auth markers).
	addr := ""
	deadline := time.Now().Add(10 * time.Second)
	for {
		if raw, err := os.ReadFile(filepath.Join(dir, "metrics-addr")); err == nil {
			addr = strings.TrimSpace(string(raw))
		}
		if addr != "" {
			if raw, err := os.ReadFile(filepath.Join(dir, "api-auth")); err == nil && strings.TrimSpace(string(raw)) == "token" {
				break
			}
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("timed out waiting for metrics-addr/api-auth (addr=%q)", addr)
		}
		time.Sleep(25 * time.Millisecond)
	}
	get := func(path, token string) int {
		req, _ := http.NewRequest(http.MethodGet, "http://"+addr+path, nil)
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
	if code := get("/api/v1/version", ""); code != 401 {
		t.Errorf("version without token: %d, want 401", code)
	}
	if code := get("/api/v1/version", "wrong"); code != 401 {
		t.Errorf("version with wrong token: %d, want 401", code)
	}
	if code := get("/api/v1/version", "test-token-123"); code != 200 {
		t.Errorf("version with right token: %d, want 200", code)
	}
	if code := get("/api/v1/health", ""); code != 200 {
		t.Errorf("health without token: %d, want 200 (probe exemption)", code)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("daemon Run returned error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("daemon did not exit after cancel")
	}
}
