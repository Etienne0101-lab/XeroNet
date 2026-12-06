// Controller loop (Phase 5, ADR-023/026): runs inside the daemon's
// probe cycle when cfg.Controller is set. Each cycle it builds an
// alert Snapshot from the same state files the API and /metrics read
// (probe-state.json, DTN store stats, deadmesh-state.json,
// ha-state.json, optimizer-state.json), evaluates the alert rules
// (controller.Evaluate — the same names/thresholds/durations as the
// rendered Prometheus rules), writes alerts.json, logs firing/cleared
// transitions to ngpfi.log (layer l6-controller), and — only when the
// firing set changes — POSTs the alerts.json content to the opt-in
// NGPFI_ALERT_WEBHOOK (5 s timeout, best-effort, never fatal, no
// retries; NGPFI_ALERT_WEBHOOK_TOKEN, when set, is sent as a Bearer
// header — Phase 6, ADR-033).
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"ngpfi/cli/internal/controller"
	"ngpfi/cli/internal/deadmesh"
	"ngpfi/cli/internal/dtn"
	"ngpfi/cli/internal/optimizer"
)

// controllerLoop carries the alert evaluator's memory across cycles:
// first-seen times (the `for` durations are wall-clock), the previous
// cycle's HA state (for HAPromotion), and the previous firing set
// (for transition logging and webhook-on-change).
type controllerLoop struct {
	firstSeen  map[string]time.Time
	prevHA     *controller.HAState
	prevFiring map[string]controller.FiringAlert
	seeded     bool
	client     *http.Client
}

func newControllerLoop() *controllerLoop {
	return &controllerLoop{
		firstSeen:  map[string]time.Time{},
		prevFiring: map[string]controller.FiringAlert{},
		client:     &http.Client{Timeout: 5 * time.Second},
	}
}

// tick runs one controller evaluation cycle. It never fails the
// daemon: every unreadable state file just narrows what the snapshot
// knows, and every write/log/webhook failure is logged, never fatal.
func (l *controllerLoop) tick(cfg Config, lg *log.Logger, svc *services) {
	now := time.Now().UTC()
	stateDir := cfg.StateDir

	// Seed firstSeen from the previous alerts.json (so a daemon
	// restart does not reset the `for` clock on alerts that were
	// already firing).
	if !l.seeded {
		l.seeded = true
		if af, err := controller.ReadAlertsFile(stateDir); err == nil {
			for _, f := range af.Firing {
				if since, err := time.Parse(time.RFC3339, f.Since); err == nil {
					l.firstSeen[f.Alert] = since
					l.prevFiring[f.Alert] = f
				}
			}
		}
	}

	snap := controller.Snapshot{TierHealth: map[string]bool{}}

	// Probe tiers + active tier (probe-state.json, written this
	// cycle by the daemon itself).
	var ps ProbeState
	if data, err := os.ReadFile(filepath.Join(stateDir, "probe-state.json")); err == nil {
		if err := json.Unmarshal(data, &ps); err == nil {
			snap.Active = ps.Active
			for _, t := range []string{"P1", "P2", "P3", "P4"} {
				snap.TierHealth[t] = ps.Tiers[t].Health == "up"
			}
		}
	}

	// DTN stats (the daemon's live store when available, else a
	// fresh open of the on-disk store; an unreadable store means
	// "no DTN backlog known", never an invented depth).
	var stats dtn.Stats
	if svc != nil && svc.store != nil {
		if s, err := svc.store.Stats(); err == nil {
			stats = s
		}
	} else if st, err := dtn.Open(stateDir); err == nil {
		if s, err := st.Stats(); err == nil {
			stats = s
		}
	}
	snap.DTNDepth = stats.Total
	snap.DTNOldestAgeS = stats.OldestAgeS

	// Deadmesh bridge.
	if dst, err := deadmesh.ReadState(stateDir); err == nil {
		snap.DeadmeshActive = dst.Active
	}

	// HA: current state from ha-state.json; previous from loop memory.
	var ha haFile
	if data, err := os.ReadFile(filepath.Join(stateDir, "ha-state.json")); err == nil {
		if err := json.Unmarshal(data, &ha); err == nil && ha.Node != "" {
			snap.HA = &controller.HAState{Node: ha.Node, State: ha.State}
		}
	}
	snap.PrevHA = l.prevHA

	// Optimizer.
	var opt optimizer.State
	if data, err := os.ReadFile(filepath.Join(stateDir, "optimizer-state.json")); err == nil {
		if err := json.Unmarshal(data, &opt); err == nil {
			snap.OptimizerEnabled = opt.Enabled
			snap.OptimizerCandidates = len(opt.Candidates)
		}
	}

	states := controller.Evaluate(snap, l.firstSeen, now)
	// Advance firstSeen: newly-true conditions start their clock
	// now; conditions that no longer hold drop out.
	seen := map[string]bool{}
	for _, st := range states {
		seen[st.Alert] = true
		if _, ok := l.firstSeen[st.Alert]; !ok {
			l.firstSeen[st.Alert] = st.Since
		}
	}
	for name := range l.firstSeen {
		if !seen[name] {
			delete(l.firstSeen, name)
		}
	}
	// Firing set (only the entries whose `for` duration elapsed).
	firing := []controller.FiringAlert{}
	firingByName := map[string]controller.FiringAlert{}
	for _, st := range states {
		if !st.Firing {
			continue
		}
		f := controller.FiringAlert{
			Alert: st.Alert, Severity: st.Severity,
			Since: st.Since.Format(time.RFC3339),
			Detail: st.Detail, Expr: st.Expr,
		}
		firing = append(firing, f)
		firingByName[f.Alert] = f
	}
	// Log transitions (layer l6-controller): newly firing, and
	// cleared (was firing, now absent from the firing set).
	for _, f := range firing {
		if _, was := l.prevFiring[f.Alert]; !was {
			lg.Printf("alert firing: %s (%s) — %s", f.Alert, f.Severity, f.Detail)
			appendEvent(stateDir, eventLog{TS: now.Format(time.RFC3339), Layer: "l6-controller",
				Event: "alert-firing", Detail: fmt.Sprintf("%s (%s): %s", f.Alert, f.Severity, f.Detail)})
		}
	}
	for name, prev := range l.prevFiring {
		if _, still := firingByName[name]; !still {
			lg.Printf("alert cleared: %s (%s)", name, prev.Severity)
			appendEvent(stateDir, eventLog{TS: now.Format(time.RFC3339), Layer: "l6-controller",
				Event: "alert-cleared", Detail: fmt.Sprintf("%s (%s) cleared", name, prev.Severity)})
		}
	}
	changed := len(firing) != len(l.prevFiring)
	if !changed {
		for _, f := range firing {
			if _, ok := l.prevFiring[f.Alert]; !ok {
				changed = true
				break
			}
		}
	}
	if changed {
		if err := controller.WriteAlerts(stateDir, firing); err != nil {
			lg.Printf("WARNING: cannot write alerts.json: %v", err)
		} else if url := os.Getenv("NGPFI_ALERT_WEBHOOK"); url != "" {
			l.postWebhook(url, stateDir, lg)
		}
	}
	l.prevFiring = firingByName
	l.prevHA = snap.HA
}

// haFile mirrors the ha-state.json written by ngpfi-ha-notify.
type haFile struct {
	Node      string    `json:"node"`
	State     string    `json:"state"`
	VirtualIP string    `json:"virtual_ip"`
	TS        time.Time `json:"ts"`
}

// postWebhook POSTs the alerts.json content to the opt-in webhook
// (best-effort, 5 s timeout, no retries, never fatal). When
// NGPFI_ALERT_WEBHOOK_TOKEN is set it is sent as an Authorization:
// Bearer header (Phase 6, ADR-033); the token value and the URL are
// never logged. A webhook URL with a secret token in it remains an
// operator choice — the URL is never logged either.
func (l *controllerLoop) postWebhook(url, stateDir string, lg *log.Logger) {
	data, err := os.ReadFile(filepath.Join(stateDir, "alerts.json"))
	if err != nil {
		lg.Printf("WARNING: cannot read alerts.json for webhook: %v", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		lg.Printf("WARNING: alert webhook request failed: %v", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := os.Getenv("NGPFI_ALERT_WEBHOOK_TOKEN"); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := l.client.Do(req)
	if err != nil {
		lg.Printf("WARNING: alert webhook POST failed: %v", err)
		return
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		lg.Printf("WARNING: alert webhook returned HTTP %d", resp.StatusCode)
	}
}
