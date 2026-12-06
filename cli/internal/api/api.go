// Package api implements the Phase 5 REST API (ADR-024) with the
// Phase 6 additions (ADR-031/032): the /api/v1/* endpoints served by
// the daemon's HTTP server alongside /metrics. Every endpoint returns
// the frozen envelope
// {"status": "ok"|"degraded"|"error", "data": {...}, "message": "..."}
// (docs/api/README.md); the exit-code → HTTP mapping is 0→200,
// 2→422, 3→412, 4→200 + "status": "degraded". Handlers read only the
// daemon's state files and the DTN store — no new daemons, no
// privileged executor. The services/logs/doctor rows are read-only
// (Phase 6, ADR-032); service start/stop mutations stay CLI-only and
// answer 404. When the daemon is configured with an API token
// (NGPFI_API_TOKEN), every endpoint except GET /api/v1/health and
// GET /api/v1/openapi.yaml requires Authorization: Bearer <token>
// (ADR-031); /metrics is unauthenticated by design (loopback or
// MGMT-VLAN scrape target) and the web UI shell at / is a static
// asset whose data calls go through the token-protected API.
package api

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"ngpfi/cli/internal/config"
	"ngpfi/cli/internal/controller"
	"ngpfi/cli/internal/deadmesh"
	"ngpfi/cli/internal/doctor"
	"ngpfi/cli/internal/dtn"
	"ngpfi/cli/internal/failover"
	"ngpfi/cli/internal/mesh"
	"ngpfi/cli/internal/optimizer"
	"ngpfi/cli/internal/version"
)

// Server is the REST API. Config is the daemon's loaded deployment
// config (nil when the daemon runs without --config — the inventory
// endpoint then answers 412). Controller gates the inventory/HA
// endpoints: without --controller they answer 412 "controller loop
// not enabled". LocalID is this host's node id for health
// attribution ("" = the Aggregate default). Token, when non-empty,
// is the bearer token RequireToken enforces (ADR-031); it is set by
// the daemon from NGPFI_API_TOKEN and is never logged or rendered.
type Server struct {
	StateDir      string
	Config        *config.Config
	Controller    bool
	LocalID       string
	ProbeInterval time.Duration
	Token         string
}

// New builds a Server.
func New(stateDir string, cfg *config.Config, controllerEnabled bool, localID string, probeInterval time.Duration) *Server {
	return &Server{StateDir: stateDir, Config: cfg, Controller: controllerEnabled, LocalID: localID, ProbeInterval: probeInterval}
}

// RequireToken wraps an API handler with bearer-token auth (ADR-031).
// With an empty token it passes through (loopback-only binding is the
// protection then, and doctor warns on a non-loopback bind without a
// token). With a token set, every request needs
// "Authorization: Bearer <token>" except GET /api/v1/health (liveness
// probe) and GET /api/v1/openapi.yaml (public spec). Comparison is
// constant-time; a wrong token answers 401 with the frozen envelope.
func RequireToken(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token == "" {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodGet && (r.URL.Path == "/api/v1/health" || r.URL.Path == "/api/v1/openapi.yaml") {
			next.ServeHTTP(w, r)
			return
		}
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if r.Header.Get("Authorization") == "" || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("{\"status\": \"error\", \"message\": \"unauthorized: Bearer token required\"}\n"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Handler returns the API mux. Service start/stop mutations are NOT
// served here (Phase 6, ADR-032): they need a privileged
// local executor, so they stay CLI-only and answer 404 with the
// envelope instead of a stub response. The read-only rows
// (services list, logs, doctor) are implemented below.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/version", s.handleVersion)
	mux.HandleFunc("/api/v1/health", s.handleHealth)
	mux.HandleFunc("/api/v1/uplink/status", s.handleUplinkStatus)
	mux.HandleFunc("/api/v1/uplink/failover", s.handleUplinkFailover)
	mux.HandleFunc("/api/v1/mesh/peers", s.handleMeshPeers)
	mux.HandleFunc("/api/v1/dtn/queue", s.handleDTNQueue)
	mux.HandleFunc("/api/v1/dtn/flush", s.handleDTNFlush)
	mux.HandleFunc("/api/v1/optimizer/status", s.handleOptimizerStatus)
	mux.HandleFunc("/api/v1/deadmesh/status", s.handleDeadmeshStatus)
	mux.HandleFunc("/api/v1/alerts", s.handleAlerts)
	mux.HandleFunc("/api/v1/controller/inventory", s.handleInventory)
	mux.HandleFunc("/api/v1/ha/status", s.handleHAStatus)
	mux.HandleFunc("/api/v1/openapi.yaml", s.handleOpenAPI)
	mux.HandleFunc("/api/v1/services", s.handleServices)
	mux.HandleFunc("/api/v1/services/", s.handleServices)
	mux.HandleFunc("/api/v1/logs", s.handleLogs)
	mux.HandleFunc("/api/v1/doctor", s.handleDoctor)
	return mux
}

// handleServices serves GET /api/v1/services (read-only, ADR-032):
// the same list `ngpfi services list` returns, from the loaded
// deployment config (state "unknown" — the API reports configured
// services, it does not probe the runtimes). POST
// /api/v1/services/{name}/start|stop answers 404: mutations need
// the node runtime (docker/proot) and stay CLI-only.
func (s *Server) handleServices(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		s.write(w, http.StatusNotFound, "error", nil, "service start/stop is CLI-only (ngpfi services start|stop) — the API is read-only by design (ADR-032)")
		return
	}
	if r.Method != http.MethodGet {
		s.write(w, http.StatusMethodNotAllowed, "error", nil, "method not allowed")
		return
	}
	if s.Config == nil {
		s.write(w, http.StatusOK, "degraded", map[string]interface{}{"services": []interface{}{}}, "degraded: no config loaded — no services known (run the daemon with --config)")
		return
	}
	var svcs []map[string]interface{}
	for _, n := range s.Config.Nodes {
		for _, svc := range n.Services {
			svcs = append(svcs, map[string]interface{}{"node": n.ID, "service": svc, "state": "unknown"})
		}
	}
	if svcs == nil {
		svcs = []map[string]interface{}{}
	}
	s.write(w, http.StatusOK, "ok", map[string]interface{}{"services": svcs}, "")
}

// handleLogs serves GET /api/v1/logs?layer=L4 (read-only, ADR-032):
// the last 50 lines of <state-dir>/ngpfi.log, the same tail
// `ngpfi logs` prints. No follow mode over HTTP; no path parameter
// (the file is fixed — there is no way to ask for another file).
func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.write(w, http.StatusMethodNotAllowed, "error", nil, "method not allowed")
		return
	}
	data, err := os.ReadFile(filepath.Join(s.StateDir, "ngpfi.log"))
	if err != nil {
		s.write(w, http.StatusOK, "degraded", map[string]interface{}{"lines": []interface{}{}}, "degraded: no logs yet (log file appears once a daemon runs)")
		return
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if layer := r.URL.Query().Get("layer"); layer != "" {
		var filtered []string
		for _, l := range lines {
			if strings.Contains(l, "layer="+layer) || strings.Contains(l, "["+layer+"]") {
				filtered = append(filtered, l)
			}
		}
		lines = filtered
	}
	if len(lines) > 50 {
		lines = lines[len(lines)-50:]
	}
	if lines == nil {
		lines = []string{}
	}
	s.write(w, http.StatusOK, "ok", map[string]interface{}{"lines": lines}, "")
}

// handleDoctor serves GET /api/v1/doctor (read-only, ADR-032): it
// runs the same in-process checks as `ngpfi doctor` (host checks
// plus the controller checks for this state dir) and returns the
// full report. The envelope status follows the doctor exit codes:
// 0 → ok, 4 → degraded, 3 → error with HTTP 412.
func (s *Server) handleDoctor(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.write(w, http.StatusMethodNotAllowed, "error", nil, "method not allowed")
		return
	}
	identity := "/var/lib/ngpfi/reticulum"
	if s.Config != nil && s.Config.Security.Reticulum.IdentityPath != "" {
		identity = s.Config.Security.Reticulum.IdentityPath
	}
	rep := doctor.Run(identity)
	nodes := 0
	if s.Config != nil {
		nodes = len(s.Config.Nodes)
	}
	for _, c := range doctor.RunControllerChecks(s.StateDir, nodes, s.Config != nil) {
		rep.AddCheck(c)
	}
	switch rep.ExitCode() {
	case 0:
		s.write(w, http.StatusOK, "ok", rep, "")
	case 4:
		s.write(w, http.StatusOK, "degraded", rep, "")
	default:
		s.write(w, http.StatusPreconditionFailed, "error", rep, "doctor found failing checks")
	}
}

func (s *Server) write(w http.ResponseWriter, code int, status string, data interface{}, message string) {
	out := map[string]interface{}{"status": status}
	if data != nil {
		out["data"] = data
	}
	if message != "" {
		out["message"] = message
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(append(b, '\n'))
}

func (s *Server) readJSON(name string, v interface{}) error {
	data, err := os.ReadFile(filepath.Join(s.StateDir, name))
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.write(w, http.StatusMethodNotAllowed, "error", nil, "method not allowed")
		return
	}
	s.write(w, http.StatusOK, "ok", map[string]interface{}{
		"version": version.Version, "go": runtime.Version(),
		"os": runtime.GOOS, "arch": runtime.GOARCH,
	}, "")
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.write(w, http.StatusMethodNotAllowed, "error", nil, "method not allowed")
		return
	}
	rep := controller.Aggregate(s.StateDir, s.Config, s.LocalID, s.ProbeInterval)
	status := "ok"
	if rep.Overall != "ok" {
		status = "degraded"
	}
	s.write(w, http.StatusOK, status, rep, "")
}

// probeState mirrors daemon.ProbeState (the daemon imports this
// package for its loop; the reverse would be a cycle).
type probeState struct {
	UpdatedAt   time.Time `json:"updated_at"`
	Active      string    `json:"active"`
	P1Source    string    `json:"p1_source"`
	Transitions int       `json:"transitions"`
	DTNEnabled  bool      `json:"dtn_enabled"`
	Override    interface{} `json:"override,omitempty"`
	Tiers       map[string]struct {
		Health    string `json:"health"`
		LatencyMs int    `json:"latency_ms"`
	} `json:"tiers"`
}

func (s *Server) handleUplinkStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.write(w, http.StatusMethodNotAllowed, "error", nil, "method not allowed")
		return
	}
	// Same loaders and data shape as `ngpfi uplink status --json`
	// (cli.go cmdUplinkStatus): probe-state.json is authoritative,
	// failover-state.json is the fallback.
	var ps *probeState
	if v, err := func() (*probeState, error) {
		var p probeState
		if err := s.readJSON("probe-state.json", &p); err != nil {
			return nil, err
		}
		return &p, nil
	}(); err == nil {
		ps = v
	}
	var fs *failover.State
	if data, err := os.ReadFile(filepath.Join(s.StateDir, "failover-state.json")); err == nil {
		var st failover.State
		if err := json.Unmarshal(data, &st); err == nil && st.Health != nil {
			fs = &st
		}
	}
	tiers := []map[string]interface{}{}
	for _, t := range failover.AllTiers {
		health := "unknown"
		latency := -1
		if ps != nil {
			if tp, ok := ps.Tiers[fmt.Sprintf("P%d", int(t))]; ok {
				health = tp.Health
				latency = tp.LatencyMs
			}
		} else if fs != nil {
			switch fs.Health[t] {
			case failover.Up:
				health = "up"
			case failover.Down:
				health = "down"
			}
		}
		tiers = append(tiers, map[string]interface{}{
			"tier": fmt.Sprintf("P%d", int(t)), "name": failover.TierNames[t],
			"health": health, "latency_ms": latency,
		})
	}
	active := "P1"
	dtnEnabled := false
	transitions := 0
	p1Source := "depin"
	var override interface{}
	if ps != nil {
		active, dtnEnabled, transitions, p1Source = ps.Active, ps.DTNEnabled, ps.Transitions, ps.P1Source
		override = ps.Override
	} else if fs != nil {
		active = fmt.Sprintf("P%d", int(fs.Active))
		dtnEnabled = fs.DTNEnabled
		transitions = fs.Transitions
		if fs.Override != nil {
			override = map[string]interface{}{"tier": fmt.Sprintf("P%d", int(fs.Override.Tier)), "sticky": fs.Override.Sticky, "expires_at": fs.Override.ExpiresAt}
		}
	}
	data := map[string]interface{}{
		"active": active, "p1_source": p1Source, "tiers": tiers,
		"dtn_enabled": dtnEnabled, "transitions": transitions, "override": override,
		"state_persisted": fs != nil, "daemon_state": ps != nil,
	}
	if opt, err := s.loadOptimizer(); err == nil && opt != nil {
		data["optimizer"] = map[string]interface{}{
			"enabled": opt.Enabled, "selected": opt.Selected,
			"selected_ssid": opt.SelectedSSID, "decision": opt.Decision,
			"portal_action_required": opt.PortalAction,
		}
	}
	if ps == nil && fs == nil {
		s.write(w, http.StatusOK, "degraded", data, "degraded: no gateway uplink state yet — run on a provisioned gateway (Phase 2 daemon) or force a path with `ngpfi uplink failover <tier>`")
		return
	}
	s.write(w, http.StatusOK, "ok", data, fmt.Sprintf("active uplink: %s (via %s, DTN %v, %d transition(s))", active, p1Source, dtnEnabled, transitions))
}

func (s *Server) loadOptimizer() (*optimizer.State, error) {
	var st optimizer.State
	if err := s.readJSON("optimizer-state.json", &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func (s *Server) handleUplinkFailover(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.write(w, http.StatusMethodNotAllowed, "error", nil, "method not allowed")
		return
	}
	var body struct {
		Tier   string `json:"tier"`
		Sticky bool   `json:"sticky"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.write(w, http.StatusUnprocessableEntity, "error", nil, fmt.Sprintf("invalid request body: %v", err))
		return
	}
	tier, ok := failover.ParseTier(body.Tier)
	if !ok {
		s.write(w, http.StatusUnprocessableEntity, "error", nil, fmt.Sprintf("invalid tier %q (want p1|p2|p3|p4)", body.Tier))
		return
	}
	// Same transition as `ngpfi uplink failover <tier>` (cli.go
	// cmdUplinkFailoverManual): load the existing state, apply the
	// manual-failover event, persist. The daemon applies it within
	// one probe interval.
	st := failover.NewState()
	if data, err := os.ReadFile(filepath.Join(s.StateDir, "failover-state.json")); err == nil {
		var existing failover.State
		if err := json.Unmarshal(data, &existing); err == nil && existing.Health != nil {
			st = existing
		}
	}
	ev := failover.Event{Kind: failover.ManualFailover, Tier: tier, At: time.Now()}
	if body.Sticky && st.Override != nil {
		st.Override.Sticky = true
	}
	next, actions := failover.Transition(st, ev)
	if body.Sticky && next.Override != nil {
		next.Override.Sticky = true
		next.Override.ExpiresAt = time.Time{}
	}
	if err := os.MkdirAll(s.StateDir, 0o755); err != nil {
		s.write(w, http.StatusInternalServerError, "error", nil, err.Error())
		return
	}
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		s.write(w, http.StatusInternalServerError, "error", nil, err.Error())
		return
	}
	if err := os.WriteFile(filepath.Join(s.StateDir, "failover-state.json"), data, 0o644); err != nil {
		s.write(w, http.StatusInternalServerError, "error", nil, err.Error())
		return
	}
	detail := fmt.Sprintf("manual failover to P%d (%s)", int(tier), failover.TierNames[tier])
	if body.Sticky {
		detail += " — sticky (no expiry)"
	} else {
		detail += " — override expires in 1h"
	}
	detail += " (the daemon applies it within one probe interval)"
	s.appendEvent("override-set", tier, detail)
	s.write(w, http.StatusOK, "ok", map[string]interface{}{
		"active": fmt.Sprintf("P%d", int(next.Active)), "dtn_enabled": next.DTNEnabled, "actions": actions,
	}, detail)
}

// appendEvent appends one JSON-lines event to ngpfi.log (same shape
// as the CLI's appendDaemonEvent).
func (s *Server) appendEvent(event string, tier failover.Tier, detail string) {
	line, err := json.Marshal(map[string]interface{}{
		"ts": time.Now().UTC().Format(time.RFC3339), "layer": "l4-uplink",
		"event": event, "tier": fmt.Sprintf("P%d", int(tier)), "detail": detail,
	})
	if err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(s.StateDir, "ngpfi.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}

func (s *Server) handleMeshPeers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.write(w, http.StatusMethodNotAllowed, "error", nil, "method not allowed")
		return
	}
	st, err := mesh.Load(s.StateDir)
	if err != nil {
		if errors.Is(err, mesh.ErrNoMeshState) {
			s.write(w, http.StatusOK, "degraded", map[string]interface{}{"peers": []interface{}{}}, "degraded: "+err.Error())
			return
		}
		s.write(w, http.StatusInternalServerError, "error", nil, err.Error())
		return
	}
	st.Prune(time.Now(), mesh.PurgeTimeout)
	peers := st.Peers()
	rows := make([]map[string]interface{}, 0, len(peers))
	for _, p := range peers {
		rows = append(rows, map[string]interface{}{
			"node_id": p.NodeID, "transport": p.Transport, "next_hop": p.NextHop,
			"tq": p.TQ, "hops": p.Hops, "direct": p.Direct,
			"gateway_advertised": p.Gateway, "source": p.Source,
			"last_seen": p.LastSeen.UTC().Format(time.RFC3339),
		})
	}
	s.write(w, http.StatusOK, "ok", map[string]interface{}{"observer": st.Observer, "peers": rows}, "")
}

func (s *Server) handleDTNQueue(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.write(w, http.StatusMethodNotAllowed, "error", nil, "method not allowed")
		return
	}
	st, err := dtn.Open(s.StateDir)
	if err != nil {
		s.write(w, http.StatusInternalServerError, "error", nil, err.Error())
		return
	}
	stats, err := st.Stats()
	if err != nil {
		s.write(w, http.StatusInternalServerError, "error", nil, err.Error())
		return
	}
	bundles, err := st.List()
	if err != nil {
		s.write(w, http.StatusInternalServerError, "error", nil, err.Error())
		return
	}
	list := make([]map[string]interface{}, 0, len(bundles))
	for _, b := range bundles {
		list = append(list, map[string]interface{}{
			"id": b.ID, "destination": b.Destination, "priority": b.Priority,
			"bytes": b.Bytes, "queued_at": b.QueuedAt, "seq": b.Seq,
		})
	}
	s.write(w, http.StatusOK, "ok", map[string]interface{}{
		"total": stats.Total, "depth": stats.Depth,
		"oldest_id": stats.OldestID, "oldest_age_s": stats.OldestAgeS,
		"enqueued_total": stats.Enqueued, "flushed_total": stats.Flushed,
		"bundles": list,
	}, "")
}

func (s *Server) handleDTNFlush(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.write(w, http.StatusMethodNotAllowed, "error", nil, "method not allowed")
		return
	}
	st, err := dtn.Open(s.StateDir)
	if err != nil {
		s.write(w, http.StatusInternalServerError, "error", nil, err.Error())
		return
	}
	flushed, err := st.Flush(context.Background(), &dtn.SinkTransport{StateDir: s.StateDir})
	ids := make([]string, 0, len(flushed))
	for _, b := range flushed {
		ids = append(ids, b.ID)
	}
	data := map[string]interface{}{"flushed": len(flushed), "ids": ids}
	if err != nil {
		s.write(w, http.StatusInternalServerError, "error", data, fmt.Sprintf("flush stopped after %d bundle(s): %v", len(flushed), err))
		return
	}
	s.write(w, http.StatusOK, "ok", data, fmt.Sprintf("flushed %d bundle(s)", len(flushed)))
}

func (s *Server) handleOptimizerStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.write(w, http.StatusMethodNotAllowed, "error", nil, "method not allowed")
		return
	}
	st, err := s.loadOptimizer()
	if err != nil {
		s.write(w, http.StatusOK, "degraded", map[string]interface{}{"candidates": []interface{}{}},
			"degraded: no optimizer state yet — the daemon has not run with the optimizer enabled (see `ngpfi daemon`, docs/deployment-guide.md)")
		return
	}
	cands := make([]map[string]interface{}, 0, len(st.Candidates))
	for _, c := range st.Candidates {
		cands = append(cands, map[string]interface{}{
			"id": c.ID, "ssid": c.SSID, "kind": string(c.Kind), "signal_dbm": c.SignalDBm,
			"latency_ms": c.LatencyMs, "loss_pct": c.LossPct, "bandwidth_kbps": c.BandwidthKbps,
			"portal": string(c.Portal), "score": c.Score, "eligible": c.Eligible, "reason": c.Reason,
		})
	}
	s.write(w, http.StatusOK, "ok", map[string]interface{}{
		"enabled": st.Enabled, "interface": st.Interface,
		"selected": st.Selected, "selected_ssid": st.SelectedSSID,
		"decision": st.Decision, "portal_action_required": st.PortalAction,
		"candidates": cands, "updated_at": st.UpdatedAt,
	}, "")
}

func (s *Server) handleDeadmeshStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.write(w, http.StatusMethodNotAllowed, "error", nil, "method not allowed")
		return
	}
	st, err := deadmesh.ReadState(s.StateDir)
	if err != nil {
		s.write(w, http.StatusInternalServerError, "error", nil, err.Error())
		return
	}
	if _, statErr := os.Stat(filepath.Join(s.StateDir, "deadmesh-state.json")); os.IsNotExist(statErr) {
		// No state file yet: the bridge never started — inactive,
		// degraded (ReadState returns a zero State with no error
		// for a missing file, so the file's existence is the signal).
		s.write(w, http.StatusOK, "degraded", map[string]interface{}{"active": false, "listening": "", "tier": nil},
			"degraded: no deadmesh state yet (bridge never started)")
		return
	}
	tier := interface{}(nil)
	if st.ActiveTier != "" {
		tier = st.ActiveTier
	}
	s.write(w, http.StatusOK, "ok", map[string]interface{}{
		"active": st.Active, "listening": st.Listening, "tier": tier,
		"sessions": st.Sessions, "started_at": st.StartedAt,
	}, "")
}

func (s *Server) handleAlerts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.write(w, http.StatusMethodNotAllowed, "error", nil, "method not allowed")
		return
	}
	af, err := controller.ReadAlertsFile(s.StateDir)
	if err != nil {
		s.write(w, http.StatusInternalServerError, "error", nil, err.Error())
		return
	}
	if af.Firing == nil {
		af.Firing = []controller.FiringAlert{}
	}
	// A missing file reads as an empty firing list with a zero
	// updated_at — the degraded status says the loop has not run.
	status := "ok"
	message := ""
	if af.UpdatedAt.IsZero() {
		status = "degraded"
		message = "degraded: no alerts file yet (controller loop has not run)"
	}
	s.write(w, http.StatusOK, status, map[string]interface{}{
		"updated_at": af.UpdatedAt, "firing": af.Firing,
	}, message)
}

func (s *Server) handleInventory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.write(w, http.StatusMethodNotAllowed, "error", nil, "method not allowed")
		return
	}
	if !s.Controller {
		s.write(w, http.StatusPreconditionFailed, "error", nil, "controller loop not enabled (run the daemon with --controller)")
		return
	}
	if s.Config == nil {
		s.write(w, http.StatusPreconditionFailed, "error", nil, "no deployment config loaded (run the daemon with --config <file>)")
		return
	}
	s.write(w, http.StatusOK, "ok", controller.BuildInventory(s.Config), "")
}

// haState mirrors the ha-state.json written by ngpfi-ha-notify.
type haState struct {
	Node      string    `json:"node"`
	State     string    `json:"state"`
	VirtualIP string    `json:"virtual_ip"`
	TS        time.Time `json:"ts"`
}

func (s *Server) handleHAStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.write(w, http.StatusMethodNotAllowed, "error", nil, "method not allowed")
		return
	}
	var hs haState
	if err := s.readJSON("ha-state.json", &hs); err != nil {
		s.write(w, http.StatusOK, "degraded", map[string]interface{}{"state": "unknown"},
			"degraded: no ha-state.json yet (no VRRP transition observed)")
		return
	}
	s.write(w, http.StatusOK, "ok", map[string]interface{}{
		"node": hs.Node, "state": hs.State, "virtual_ip": hs.VirtualIP, "ts": hs.TS,
	}, "")
}

func (s *Server) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.write(w, http.StatusMethodNotAllowed, "error", nil, "method not allowed")
		return
	}
	w.Header().Set("Content-Type", "application/yaml")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(openAPISpec))
}

// openAPISpec is embedded from openapi.yaml in this package (the
// canonical copy lives in docs/api/openapi.yaml; the test pins the
// two byte-identical).
//
//go:embed openapi.yaml
var openAPISpec string
