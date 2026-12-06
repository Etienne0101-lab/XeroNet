// Package daemon is the Phase 2 uplink health-probe daemon: a thin loop
// around the pure failover state machine (ADR-004). Every cycle it
// reloads persisted state (so a CLI `uplink failover` override is picked
// up live), scans the optimizer, probes every tier, feeds the results
// into failover.Transition, and performs the returned actions — routing
// switch, DTN flag, structured event log. The state machine itself does
// no I/O; this loop is the only place side effects happen.
//
// Phase 4 (ADR-019/021/022): the daemon also owns the DTN queue
// service (flush on uplink-up, on a timer, or on the flush-requested
// marker), the deadmesh SOCKS5 bridge (started on dtn-enabled, drained
// and stopped on dtn-disabled — never while P1–P3 are healthy), the
// DTN hook script, and the /metrics endpoint.
//
// State files (all under the state dir, default ~/.local/state/ngpfi):
//
//	failover-state.json  the machine state (also written by `uplink failover`)
//	probe-state.json     per-tier health/latency, active path, P1 source, transitions
//	optimizer-state.json optimizer candidates, scores, selection, portal action
//	portal-attestations.json operator portal clearances (CLI-written, daemon-merged)
//	routing-model.json   written by the sim routing driver (the switch record)
//	dtn-enabled          marker file, present exactly while on P4 (R5)
//	dtn-queue.json       DTN bundle snapshot (Phase 4 store; see cli/internal/dtn)
//	dtn/wal.log          DTN append-only WAL (crash recovery)
//	dtn-deliveries.jsonl DTN delivery audit log
//	dtn-flush-requested  marker file: flush the queue now (hook / operator)
//	metrics-addr         actual address the /metrics endpoint bound to
//	deadmesh-state.json  deadmesh bridge state (listening, active, tier)
//	ngpfi.log            structured JSON event log (read by `ngpfi logs`)
//
// The daemon never invents a probe result: a probe error counts as a
// failed probe for that tier (an unmeasurable tier cannot be trusted).
// Thresholds are the state machine's constants (R2 = 3, R4 = 5); config
// down_threshold/up_threshold values that differ are warned about at
// startup and otherwise ignored — making thresholds parameters of the
// machine is a Phase 6 cleanup, not a silent Phase 2 change.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"ngpfi/cli/internal/api"
	"ngpfi/cli/internal/config"
	"ngpfi/cli/internal/deadmesh"
	"ngpfi/cli/internal/dtn"
	"ngpfi/cli/internal/failover"
	"ngpfi/cli/internal/optimizer"
	"ngpfi/cli/internal/prober"
	"ngpfi/cli/internal/routing"
	"ngpfi/cli/internal/webui"
)

// Config for one daemon run.
type Config struct {
	StateDir      string
	ConfigPath    string // "" = defaults (30s probe, thresholds 3/5)
	ProbeInterval time.Duration
	Prober        prober.Prober
	Scanner       optimizer.Scanner // nil = optimizer disabled
	Routing       routing.Driver
	// TierInterfaces overrides the per-tier egress interface.
	// Empty entries fall back to the config file / defaults.
	TierInterfaces map[failover.Tier]string
	MaxCycles      int // 0 = run until ctx is done (chaos tests set a cap)
	Logger         *log.Logger
	// Phase 4 (ADR-019/021/022).
	MetricsAddr     string        // "" = metrics disabled; cmdDaemon defaults this to 127.0.0.1:9100; "127.0.0.1:0" = ephemeral port (tests)
	DeadmeshListen  string        // "" = 127.0.0.1:1080 default
	DTNFlushInterval time.Duration // 0 = 60s default
	HookScript      string        // "" = NGPFI_DTN_HOOK, then /usr/local/lib/ngpfi/dtn-hook.sh, then inline fallback
	// Phase 5 (ADR-023/029).
	Controller bool   // enable the controller loop (inventory, health aggregation, alerting) + inventory/HA API endpoints
	NodeID     string // this host's node id (NGPFI_NODE_ID / --node-id); "" = unknown — health attributes probe-state to the single gateway, if any
	// Phase 6 (ADR-031).
	APIToken string // "" = no token auth (loopback-only binding is the protection); set from NGPFI_API_TOKEN by cmdDaemon. Never logged.
}

// services is the Phase 4 service set the daemon owns: the DTN store +
// flush scheduler, the deadmesh bridge, and the resolved hook script.
// A nil store means the DTN store could not be opened (logged at
// startup); DTN actions then no-op with a warning and the failover
// loop keeps running — the uplink plane must never die with the queue.
type services struct {
	store  *dtn.Store
	flush  *dtn.Service
	bridge *deadmesh.Server
	hook   string
	lg     *log.Logger
}

// TierProbe is one tier's probe state in probe-state.json.
type TierProbe struct {
	Health    string    `json:"health"`
	LatencyMs int       `json:"latency_ms"`
	LastProbe time.Time `json:"last_probe"`
	FailCount int       `json:"fail_count"`
	OKCount   int       `json:"ok_count"`
}

// OverrideJSON is the manual override in probe-state.json.
type OverrideJSON struct {
	Tier      string    `json:"tier"`
	ExpiresAt time.Time `json:"expires_at,omitempty"`
	Sticky    bool      `json:"sticky"`
}

// ProbeState is probe-state.json.
type ProbeState struct {
	UpdatedAt     time.Time            `json:"updated_at"`
	Active        string               `json:"active"`
	P1Source      string               `json:"p1_source"` // depin | nycwifi
	P1SourceScore float64              `json:"p1_source_score,omitempty"`
	Transitions   int                  `json:"transitions"`
	DTNEnabled    bool                 `json:"dtn_enabled"`
	Override      *OverrideJSON        `json:"override,omitempty"`
	Tiers         map[string]TierProbe `json:"tiers"`
}

type eventLog struct {
	TS          string `json:"ts"`
	Layer       string `json:"layer"`
	Event       string `json:"event"`
	Tier        string `json:"tier,omitempty"`
	Detail      string `json:"detail,omitempty"`
	Transitions int    `json:"transitions,omitempty"`
}

func (c *Config) logger() *log.Logger {
	if c.Logger != nil {
		return c.Logger
	}
	return log.New(os.Stderr, "ngpfi-daemon: ", log.LstdFlags)
}

// Run executes the daemon loop until ctx is done or MaxCycles is hit.
func Run(ctx context.Context, cfg Config) error {
	lg := cfg.logger()
	if cfg.Prober == nil {
		return fmt.Errorf("daemon needs a prober (sim or real)")
	}
	if cfg.Routing == nil {
		return fmt.Errorf("daemon needs a routing driver (sim or ip)")
	}
	if err := os.MkdirAll(cfg.StateDir, 0o755); err != nil {
		return err
	}

	// Load the deployment config for thresholds, interfaces, and the
	// optimizer block. Missing config = defaults.
	var depCfg *config.Config
	interval := cfg.ProbeInterval
	if cfg.ConfigPath != "" {
		c, _, err := config.Load(cfg.ConfigPath)
		if err != nil {
			return fmt.Errorf("daemon: cannot load config %s: %w", cfg.ConfigPath, err)
		}
		depCfg = c
		if interval <= 0 {
			interval = time.Duration(c.Uplink.ProbeInterval) * time.Second
		}
		if c.Uplink.DownThreshold != failover.DownThreshold || c.Uplink.UpThreshold != failover.UpThreshold {
			lg.Printf("WARNING: config thresholds down=%d up=%d differ from the state machine (R2=%d, R4=%d); machine constants win (see ADR-013)",
				c.Uplink.DownThreshold, c.Uplink.UpThreshold, failover.DownThreshold, failover.UpThreshold)
		}
	}
	if interval <= 0 {
		interval = 30 * time.Second
	}
	if interval < 5*time.Second {
		lg.Printf("WARNING: probe interval %v is below the 5s deployment minimum — test override only", interval)
	}

	optimizerEnabled := cfg.Scanner != nil && depCfg != nil && depCfg.Uplink.Optimizer != nil && depCfg.Uplink.Optimizer.Enabled
	wlanIface := ""
	if depCfg != nil && depCfg.Uplink.Optimizer != nil && depCfg.Uplink.Optimizer.WiFiInterface != "" {
		wlanIface = depCfg.Uplink.Optimizer.WiFiInterface
	}
	if wlanIface == "" {
		wlanIface = wlanInterface(depCfg)
	}

	lg.Printf("daemon starting: probe interval %v, prober=%T, routing=%s, optimizer=%v",
		interval, cfg.Prober, cfg.Routing.Name(), optimizerEnabled)

	state := loadState(cfg.StateDir)
	// Reconcile the DTN marker with the loaded state (R5).
	if err := setDTNMarker(cfg.StateDir, state.DTNEnabled); err != nil {
		lg.Printf("WARNING: cannot reconcile DTN marker: %v", err)
	}

	// --- Phase 4 services: DTN store, /metrics, deadmesh bridge ---
	svc := &services{lg: lg, hook: resolveHook(cfg)}
	if st, err := dtn.Open(cfg.StateDir); err != nil {
		lg.Printf("WARNING: DTN store unavailable (%v) — DTN actions disabled, failover continues", err)
	} else {
		svc.store = st
		interval := cfg.DTNFlushInterval
		if interval <= 0 {
			interval = 60 * time.Second
		}
		svc.flush = dtn.NewService(st, &dtn.SinkTransport{StateDir: cfg.StateDir}, interval)
		if stats, err := st.Stats(); err != nil {
			lg.Printf("WARNING: cannot read DTN queue stats: %v", err)
		} else {
			lg.Printf("DTN store open: %d bundle(s) queued (interactive %d, bulk %d, background %d)",
				stats.Total, stats.Depth[dtn.PriorityInteractive], stats.Depth[dtn.PriorityBulk], stats.Depth[dtn.PriorityBackground])
		}
	}
	metricsSrv := startHTTPServer(cfg, lg, svc, depCfg)
	if metricsSrv != nil {
		defer metricsSrv.Close()
	}
	// Reconcile the deadmesh bridge with the loaded state: a rebooted
	// daemon on P4 must re-assert the bridge, just as it re-asserts
	// the route. On P1–P3 the bridge stays down (ADR-021).
	if state.DTNEnabled {
		svc.startBridge(cfg, "P4")
	}
	defer svc.stopBridge()

	p1Source := "depin"
	p1Score := 0.0
	wifiID := ""
	attached := ""
	// Controller loop state (Phase 5, ADR-023/026): created once,
	// ticked after every probe cycle when --controller is set.
	ctrlLoop := newControllerLoop()
	// Reconcile the routing driver with the loaded state at startup:
	// a rebooted daemon must re-assert the active path even when the
	// tier has not changed (the kernel/model hold no memory of it).
	if err := cfg.Routing.SetActive(ctx, state.Active, switchIfaces(cfg, depCfg, wlanIface, p1Source)[state.Active]); err != nil {
		lg.Printf("WARNING: startup routing reconcile to P%d failed: %v", int(state.Active), err)
	}
	cycle := 0
	for {
		select {
		case <-ctx.Done():
			lg.Printf("daemon stopping after %d cycles", cycle)
			return nil
		default:
		}
		if cfg.MaxCycles > 0 && cycle >= cfg.MaxCycles {
			lg.Printf("daemon stopping: max cycles %d reached", cfg.MaxCycles)
			return nil
		}
		cycle++
		now := time.Now()

		// Reload persisted state: a CLI `uplink failover` between
		// cycles is picked up live.
		if disk, err := readFailoverState(cfg.StateDir); err == nil {
			state = *disk
		}

		// Tick first: reap an expired override before picking a path.
		state, actions := failover.Transition(state, failover.Event{Kind: failover.Tick, At: now})
		applyActions(ctx, cfg, lg, &state, actions, switchIfaces(cfg, depCfg, wlanIface, p1Source), svc)

		// --- optimizer: scan, rank, select, attach, pick P1 source ---
		if optimizerEnabled {
			prevSource := p1Source
			sel, score, id := optimizeCycle(ctx, cfg, lg, depCfg, &attached)
			if id != "" {
				wifiID = id
			}
			depinDown := state.Health[failover.P1] == failover.Down
			if sel.Eligible && optimizer.WinsP1(sel, depinDown) {
				p1Source, p1Score = "nycwifi", score
			} else {
				p1Source, p1Score = "depin", 0
				wifiID = ""
			}
			// A P1 source change (DePIN <-> NYC Wi-Fi) is a routing
			// change even though the tier stays P1: re-point the
			// P1 route at the new interface and log it. It is NOT a
			// failover transition (the Transitions counter is
			// untouched — no R2/R4 threshold was crossed).
			if p1Source != prevSource && state.Active == failover.P1 {
				iface := wlanIface
				if p1Source == "depin" {
					iface = gatewayWAN(depCfg)
				}
				if err := cfg.Routing.SetActive(ctx, failover.P1, iface); err != nil {
					lg.Printf("P1 source switch to %s failed (%v)", p1Source, err)
				} else {
					lg.Printf("P1 source switched: %s -> %s (via %s)", prevSource, p1Source, iface)
					appendEvent(cfg.StateDir, eventLog{TS: time.Now().UTC().Format(time.RFC3339), Layer: "l4-uplink",
						Event: "p1-source-changed", Tier: "P1", Detail: prevSource + " -> " + p1Source + " via " + iface, Transitions: state.Transitions})
				}
			}
		}

		// --- probe every tier ---
		probes := make(map[failover.Tier]prober.Result, len(failover.AllTiers))
		for _, tier := range failover.AllTiers {
			opts := prober.Options{Interface: probeInterface(cfg, depCfg, tier, wlanIface, p1Source)}
			if tier == failover.P1 && p1Source == "nycwifi" {
				opts.WiFiNetworkID = wifiID
			}
			res, err := cfg.Prober.Probe(ctx, tier, opts)
			if err != nil {
				lg.Printf("probe P%d failed (%v) — counts as a failed probe", int(tier), err)
				res = prober.Result{Tier: tier, OK: false, LatencyMs: -1, Detail: "probe error: " + err.Error(), At: now}
			}
			probes[tier] = res
			kind := failover.ProbeFail
			if res.OK {
				kind = failover.ProbeOK
			}
			var acts []failover.Action
			state, acts = failover.Transition(state, failover.Event{Kind: kind, Tier: tier, At: res.At})
			actions = append(actions, acts...)
		}
		applyActions(ctx, cfg, lg, &state, actions, switchIfaces(cfg, depCfg, wlanIface, p1Source), svc)

		// --- Phase 4 DTN flush tick: timer / flush-requested marker ---
		// (never on P4; the service enforces that itself). A flush
		// here is a timer flush after uplink-up; the immediate flush
		// on leaving P4 happens in applyActions (ActionDTNDisabled).
		if svc.flush != nil {
			if flushed, err := svc.flush.Tick(ctx, fmt.Sprintf("P%d", int(state.Active))); err != nil {
				lg.Printf("WARNING: DTN flush tick failed: %v", err)
			} else if len(flushed) > 0 {
				lg.Printf("DTN flush tick: delivered %d bundle(s)", len(flushed))
				appendEvent(cfg.StateDir, eventLog{TS: time.Now().UTC().Format(time.RFC3339), Layer: "l5-dtn",
					Event: "dtn-flush", Detail: fmt.Sprintf("delivered %d bundle(s)", len(flushed)), Transitions: state.Transitions})
			}
		}

		// --- persist ---
		if err := saveFailoverState(cfg.StateDir, &state); err != nil {
			lg.Printf("WARNING: cannot persist failover state: %v", err)
		}
		ps := buildProbeState(state, probes, p1Source, p1Score, now)
		if err := writeJSON(filepath.Join(cfg.StateDir, "probe-state.json"), ps); err != nil {
			lg.Printf("WARNING: cannot persist probe state: %v", err)
		}

		// --- Phase 5 controller tick: alert evaluation over the
		// state files this cycle just wrote (ADR-023/026). ---
		if cfg.Controller {
			ctrlLoop.tick(cfg, lg, svc)
		}

		select {
		case <-ctx.Done():
			lg.Printf("daemon stopping after %d cycles", cycle)
			return nil
		case <-time.After(interval):
		}
	}
}

// optimizeCycle runs one optimizer pass: scan, rank, select, attach.
// It returns the selected network (zero value when none), its score,
// and its ID. The full state (candidates, decision, portal action) is
// written to optimizer-state.json here.
func optimizeCycle(ctx context.Context, cfg Config, lg *log.Logger, depCfg *config.Config, attached *string) (optimizer.Scored, float64, string) {
	scanCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cands, err := cfg.Scanner.Scan(scanCtx)
	if err != nil {
		lg.Printf("optimizer scan failed (%v) — keeping previous selection", err)
		return optimizer.Scored{}, 0, *attached
	}
	ranked := optimizer.Rank(cands)
	sel, ok := optimizer.Select(cands)
	var act *optimizer.PortalAction
	for _, s := range ranked {
		if s.Portal == optimizer.PortalPresent {
			act = &optimizer.PortalAction{NetworkID: s.ID, SSID: s.SSID,
				Action: "complete the captive-portal authentication, then run: ngpfi optimizer portal-clear " + s.ID}
			break
		}
	}
	st := optimizer.State{
		UpdatedAt:  time.Now().UTC(),
		Enabled:    true,
		Interface:  wlanInterface(depCfg),
		Candidates: ranked,
	}
	// Attestations live in portal-attestations.json (written by the
	// CLI, never by the daemon) so a daemon rewrite of
	// optimizer-state.json can never wipe one. They are merged in
	// here every cycle.
	st.Attestations = readAttestations(cfg.StateDir)
	if ok {
		st.Selected, st.SelectedSSID = sel.ID, sel.SSID
		if sel.Score > optimizer.DepinReferenceScore {
			st.Decision = fmt.Sprintf("selected %s (score %.1f) — beats DePIN reference %.0f; P1 via NYC Wi-Fi", sel.SSID, sel.Score, optimizer.DepinReferenceScore)
		} else {
			st.Decision = fmt.Sprintf("selected %s (score %.1f) — below DePIN reference %.0f; P1 stays on DePIN unless DePIN is down", sel.SSID, sel.Score, optimizer.DepinReferenceScore)
		}
		if sel.ID != *attached {
			if err := cfg.Scanner.Attach(ctx, sel.ID); err != nil {
				lg.Printf("optimizer attach to %s failed (%v) — keeping previous attachment", sel.ID, err)
				st.Decision += " (attach failed; previous attachment kept)"
			} else {
				*attached = sel.ID
				lg.Printf("optimizer attached to %s (score %.1f)", sel.SSID, sel.Score)
			}
		}
	} else {
		st.Decision = "no eligible NYC Wi-Fi network (all portal-blocked, too weak, or none found)"
		if *attached != "" {
			_ = cfg.Scanner.Detach(ctx, *attached)
			*attached = ""
		}
	}
	st.PortalAction = act
	if err := writeJSON(filepath.Join(cfg.StateDir, "optimizer-state.json"), st); err != nil {
		lg.Printf("WARNING: cannot persist optimizer state: %v", err)
	}
	if !ok {
		return optimizer.Scored{}, 0, ""
	}
	return sel, sel.Score, sel.ID
}

// applyActions performs the side effects the state machine returned:
// routing switches, the DTN flag, and the structured event log.
//
// Phase 4 (ADR-019/021): dtn-enabled also runs the p4-enter hook and
// starts the deadmesh bridge; dtn-disabled runs the uplink-up hook,
// flushes the queue now (at-least-once, through the sink transport),
// runs the p4-leave hook, and stops (drains) the bridge.
func applyActions(ctx context.Context, cfg Config, lg *log.Logger, state *failover.State, actions []failover.Action, ifaces map[failover.Tier]string, svc *services) {
	for _, a := range actions {
		switch a.Kind {
		case failover.ActionSwitchTo:
			iface := ifaces[a.Tier]
			if err := cfg.Routing.SetActive(ctx, a.Tier, iface); err != nil {
				lg.Printf("routing switch to P%d failed (%v) — state still records P%d active; operator action needed", int(a.Tier), err, int(a.Tier))
				appendEvent(cfg.StateDir, eventLog{TS: time.Now().UTC().Format(time.RFC3339), Layer: "l4-uplink",
					Event: "routing-switch-failed", Tier: fmt.Sprintf("P%d", int(a.Tier)), Detail: err.Error(), Transitions: state.Transitions})
			}
		case failover.ActionDTNEnabled:
			if err := setDTNMarker(cfg.StateDir, true); err != nil {
				lg.Printf("WARNING: cannot set DTN marker: %v", err)
			}
			svc.runHook(cfg.StateDir, "p4-enter")
			svc.startBridge(cfg, "P4")
		case failover.ActionDTNDisabled:
			if err := setDTNMarker(cfg.StateDir, false); err != nil {
				lg.Printf("WARNING: cannot clear DTN marker: %v", err)
			}
			// uplink-up hook first (it drops the flush-requested
			// marker), then flush immediately — the queue must drain
			// as soon as the IP uplink is back, not at the next timer
			// tick.
			svc.runHook(cfg.StateDir, "uplink-up")
			if svc.flush != nil {
				if flushed, err := svc.flush.FlushNow(ctx); err != nil {
					lg.Printf("WARNING: DTN flush on uplink-up failed (%v) — %d bundle(s) delivered before the failure; the rest stay queued", err, len(flushed))
				} else if len(flushed) > 0 {
					lg.Printf("DTN flush on uplink-up: delivered %d bundle(s)", len(flushed))
					appendEvent(cfg.StateDir, eventLog{TS: time.Now().UTC().Format(time.RFC3339), Layer: "l5-dtn",
						Event: "dtn-flush", Detail: fmt.Sprintf("delivered %d bundle(s) on uplink-up", len(flushed)), Transitions: state.Transitions})
				}
			}
			svc.runHook(cfg.StateDir, "p4-leave")
			svc.stopBridge()
		}
		appendEvent(cfg.StateDir, eventLog{TS: time.Now().UTC().Format(time.RFC3339), Layer: "l4-uplink",
			Event: a.Kind, Tier: tierLabel(a.Tier), Detail: a.Detail, Transitions: state.Transitions})
	}
}

// resolveHook picks the DTN hook script: NGPFI_DTN_HOOK env, then the
// Config field, then the installer path /usr/local/lib/ngpfi/dtn-hook.sh
// (when it exists and is executable). "" means the inline file-op
// fallback (logged once at startup).
func resolveHook(cfg Config) string {
	if v := os.Getenv("NGPFI_DTN_HOOK"); v != "" {
		return v
	}
	if cfg.HookScript != "" {
		return cfg.HookScript
	}
	const installed = "/usr/local/lib/ngpfi/dtn-hook.sh"
	if fi, err := os.Stat(installed); err == nil && fi.Mode()&0o111 != 0 {
		return installed
	}
	return ""
}

// runHook runs the hook script for one event, or the inline file-op
// fallback (same semantics as layers/l5-overlay/dtn/dtn-hook.sh) when
// no script resolved. A hook failure is logged, never fatal: the
// marker/queue state is the source of truth, the hook is a signal.
func (s *services) runHook(stateDir, event string) {
	if s == nil {
		return
	}
	if s.hook != "" {
		cmd := exec.Command(s.hook, event, "--state-dir", stateDir)
		cmd.Env = append(os.Environ(), "NGPFI_STATE_DIR="+stateDir)
		if out, err := cmd.CombinedOutput(); err != nil {
			s.lg.Printf("WARNING: DTN hook %s failed (%v): %s", event, err, string(out))
		}
		return
	}
	s.lg.Printf("WARNING: no DTN hook script found (set NGPFI_DTN_HOOK or install /usr/local/lib/ngpfi/dtn-hook.sh) — inline file-op fallback for %s", event)
	switch event {
	case "p4-enter":
		p := filepath.Join(stateDir, "dtn-queue.json")
		if _, err := os.Stat(p); os.IsNotExist(err) {
			_ = os.WriteFile(p, []byte("{\"bundles\":[]}\n"), 0o644)
		}
	case "uplink-up":
		_ = os.WriteFile(filepath.Join(stateDir, "dtn-flush-requested"), []byte{}, 0o644)
	case "p4-leave":
		_ = os.Remove(filepath.Join(stateDir, "dtn-flush-requested"))
	}
}

// startBridge starts the deadmesh bridge for tier P4 (no-op when one
// is already running). A bind failure is logged, never fatal.
func (s *services) startBridge(cfg Config, tier string) {
	if s == nil || s.bridge != nil {
		return
	}
	listen := cfg.DeadmeshListen
	if listen == "" {
		listen = "127.0.0.1:1080"
	}
	br, err := deadmesh.Start(deadmesh.Config{Listen: listen, StateDir: cfg.StateDir}, tier)
	if err != nil {
		s.lg.Printf("WARNING: deadmesh bridge failed to start (%v) — DTN queue still works, SOCKS5 bridge unavailable", err)
		return
	}
	s.bridge = br
	s.lg.Printf("deadmesh bridge listening on %s (active tier P4 only)", br.Addr())
}

// stopBridge drains and stops the bridge (no-op when none running).
func (s *services) stopBridge() {
	if s == nil || s.bridge == nil {
		return
	}
	s.bridge.Stop()
	s.bridge = nil
	s.lg.Printf("deadmesh bridge stopped (drained)")
}

// startHTTPServer serves GET /metrics on loopback (ADR-022/027) and,
// since Phase 5, the REST API + embedded web UI on the same mux
// (ADR-024). The address comes from cfg.MetricsAddr; "" disables the
// endpoint (the default 127.0.0.1:9100 — the address rendered
// prometheus.yml scrapes — is set by cmdDaemon, not here, so a Config
// built without the field gets no HTTP server). Callers that need an
// ephemeral port pass "127.0.0.1:0". The actual bound address is
// written to <state-dir>/metrics-addr. A bind failure is logged,
// never fatal.
func startHTTPServer(cfg Config, lg *log.Logger, svc *services, depCfg *config.Config) *http.Server {
	addr := cfg.MetricsAddr
	if addr == "" {
		return nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		lg.Printf("WARNING: HTTP endpoint failed to bind %s (%v) — metrics/API/UI unavailable", addr, err)
		return nil
	}
	actual := ln.Addr().String()
	if err := os.WriteFile(filepath.Join(cfg.StateDir, "metrics-addr"), []byte(actual+"\n"), 0o644); err != nil {
		lg.Printf("WARNING: cannot write metrics-addr: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		if svc == nil || svc.store == nil {
			// ADR-027: a missing DTN store must not fail the scrape —
			// the uplink/optimizer panels must survive a DTN outage.
			// The non-DTN series below still return 200.
			b.WriteString("# ngpfi: dtn store unavailable (DTN series omitted)\n")
		} else if text, err := svc.store.MetricsText(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		} else {
			b.WriteString(text)
		}
		b.WriteString(collectMetrics(cfg.StateDir, svc))
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = w.Write([]byte(b.String()))
	})
	// Phase 5 (ADR-024): the REST API + embedded web UI on the same
	// mux and address. The API reads the same state files the
	// controller loop writes; the UI is static (no Node, no CDN).
	probeInterval := cfg.ProbeInterval
	if probeInterval <= 0 {
		probeInterval = 30 * time.Second
	}
	apiSrv := api.New(cfg.StateDir, depCfg, cfg.Controller, cfg.NodeID, probeInterval)
	apiSrv.Token = cfg.APIToken
	// Phase 6 (ADR-031): the api-auth marker records whether a token
	// is configured — the VALUE is never written anywhere. Doctor
	// reads this file (security.api-auth) to warn on a non-loopback
	// bind without a token.
	authMarker := "none"
	if cfg.APIToken != "" {
		authMarker = "token"
	}
	if err := os.WriteFile(filepath.Join(cfg.StateDir, "api-auth"), []byte(authMarker+"\n"), 0o644); err != nil {
		lg.Printf("WARNING: cannot write api-auth: %v", err)
	}
	if cfg.APIToken != "" {
		lg.Printf("API token auth enabled (token from NGPFI_API_TOKEN; value never logged)")
	} else {
		lg.Printf("API token auth not configured — loopback-only binding is the protection; set NGPFI_API_TOKEN before binding a non-loopback address")
	}
	mux.Handle("/api/v1/", api.RequireToken(cfg.APIToken, apiSrv.Handler()))
	mux.Handle("/", webui.Handler())
	srv := &http.Server{Handler: mux}
	go func() {
		_ = srv.Serve(ln)
	}()
	lg.Printf("HTTP server listening on %s (metrics + API + UI)", actual)
	return srv
}

func tierLabel(t failover.Tier) string {
	if t == 0 {
		return ""
	}
	return fmt.Sprintf("P%d", int(t))
}

// switchIfaces maps each tier to the egress interface a routing switch
// should use: P1 via Wi-Fi uses the wlan interface, otherwise the
// gateway WAN; P3 uses the cellular provider interface; P4 has no IP
// interface (DTN queue / deadmesh bridge own the path).
func switchIfaces(cfg Config, depCfg *config.Config, wlanIface, p1Source string) map[failover.Tier]string {
	wan := gatewayWAN(depCfg)
	ifaces := map[failover.Tier]string{
		failover.P1: wan,
		failover.P2: wan,
		failover.P3: cellularInterface(depCfg),
		failover.P4: "",
	}
	if p1Source == "nycwifi" {
		ifaces[failover.P1] = wlanIface
	}
	for t, v := range cfg.TierInterfaces {
		ifaces[t] = v
	}
	return ifaces
}

// probeInterface is the egress interface a probe is pinned to: P1 via
// Wi-Fi probes over wlan; P3 probes over the cellular interface; other
// tiers probe over the default route (the prober's interface-agnostic
// DNS check is documented in cli/internal/prober).
func probeInterface(cfg Config, depCfg *config.Config, tier failover.Tier, wlanIface, p1Source string) string {
	if tier == failover.P1 && p1Source == "nycwifi" {
		return wlanIface
	}
	if tier == failover.P3 {
		return cellularInterface(depCfg)
	}
	if iface, ok := cfg.TierInterfaces[tier]; ok {
		return iface
	}
	return ""
}

// gatewayWAN returns the gateway node's WAN interface ("" when unknown).
func gatewayWAN(depCfg *config.Config) string {
	if depCfg == nil {
		return ""
	}
	for _, n := range depCfg.Nodes {
		if n.Role == "gateway" {
			return n.Interfaces["wan"]
		}
	}
	return ""
}

// cellularInterface returns the cellular provider's interface ("" when
// the config does not name one).
func cellularInterface(depCfg *config.Config) string {
	if depCfg == nil {
		return ""
	}
	if p, ok := depCfg.Uplink.Providers["cellular"]; ok {
		return p.Interface
	}
	return ""
}

// wlanInterface finds the Wi-Fi client interface from the config.
func wlanInterface(depCfg *config.Config) string {
	if depCfg == nil {
		return ""
	}
	if depCfg.Uplink.Optimizer != nil && depCfg.Uplink.Optimizer.WiFiInterface != "" {
		return depCfg.Uplink.Optimizer.WiFiInterface
	}
	for _, n := range depCfg.Nodes {
		if w, ok := n.Interfaces["wlan"]; ok {
			return w
		}
	}
	return ""
}

// setDTNMarker creates/removes the dtn-enabled marker file (R5). The
// Phase 4 DTN daemon watches this file; the flag is real and testable
// now even though the daemon itself lands in Phase 4.
func setDTNMarker(stateDir string, enabled bool) error {
	p := filepath.Join(stateDir, "dtn-enabled")
	if enabled {
		return os.WriteFile(p, []byte("DTN queue enabled: active uplink is P4 (deadmesh/LoRa).\n"), 0o644)
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func appendEvent(stateDir string, ev eventLog) {
	data, err := json.Marshal(ev)
	if err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(stateDir, "ngpfi.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(data, '\n'))
}

func buildProbeState(s failover.State, probes map[failover.Tier]prober.Result, p1Source string, p1Score float64, now time.Time) ProbeState {
	ps := ProbeState{
		UpdatedAt:     now.UTC(),
		Active:        fmt.Sprintf("P%d", int(s.Active)),
		P1Source:      p1Source,
		P1SourceScore: p1Score,
		Transitions:   s.Transitions,
		DTNEnabled:    s.DTNEnabled,
		Tiers:         map[string]TierProbe{},
	}
	if s.Override != nil {
		ps.Override = &OverrideJSON{Tier: fmt.Sprintf("P%d", int(s.Override.Tier)), ExpiresAt: s.Override.ExpiresAt, Sticky: s.Override.Sticky}
	}
	for _, t := range failover.AllTiers {
		health := "unknown"
		switch s.Health[t] {
		case failover.Up:
			health = "up"
		case failover.Down:
			health = "down"
		}
		tp := TierProbe{Health: health, FailCount: s.FailCount[t], OKCount: s.OKCount[t], LastProbe: now.UTC()}
		if r, ok := probes[t]; ok {
			tp.LatencyMs = r.LatencyMs
			tp.LastProbe = r.At.UTC()
		}
		ps.Tiers[fmt.Sprintf("P%d", int(t))] = tp
	}
	return ps
}

func writeJSON(path string, v interface{}) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// readAttestations reads portal-attestations.json (operator portal
// clearances recorded by `ngpfi optimizer portal-clear`). Missing or
// corrupt file means no attestations — never a daemon failure.
func readAttestations(stateDir string) map[string]string {
	data, err := os.ReadFile(filepath.Join(stateDir, "portal-attestations.json"))
	if err != nil {
		return nil
	}
	var atts map[string]string
	if err := json.Unmarshal(data, &atts); err != nil {
		return nil
	}
	return atts
}

func failoverStatePath(stateDir string) string {
	return filepath.Join(stateDir, "failover-state.json")
}

func loadState(stateDir string) failover.State {
	if st, err := readFailoverState(stateDir); err == nil {
		return *st
	}
	return failover.NewState()
}

func readFailoverState(stateDir string) (*failover.State, error) {
	data, err := os.ReadFile(failoverStatePath(stateDir))
	if err != nil {
		return nil, err
	}
	var st failover.State
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, err
	}
	if st.Health == nil || st.FailCount == nil || st.OKCount == nil {
		return nil, fmt.Errorf("corrupt failover state")
	}
	return &st, nil
}

func saveFailoverState(stateDir string, st *failover.State) error {
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(failoverStatePath(stateDir), data, 0o644)
}
