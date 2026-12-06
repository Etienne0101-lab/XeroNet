package controller

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// FiringAlert is one entry of alerts.json (written by the controller
// loop, read by /api/v1/alerts, the CLI, and the metrics collector).
// Since is RFC 3339; Expr is the Prometheus expression for the same
// condition (ADR-026 — the two evaluators share names, thresholds
// and durations).
type FiringAlert struct {
	Alert    string `json:"alert"`
	Severity string `json:"severity"`
	Since    string `json:"since"`
	Detail   string `json:"detail"`
	Expr     string `json:"expr"`
}

// AlertsFile is alerts.json.
type AlertsFile struct {
	UpdatedAt time.Time     `json:"updated_at"`
	Firing    []FiringAlert `json:"firing"`
}

// ReadAlertsFile reads the whole alerts.json file (updated_at +
// firing list); a missing file returns an empty firing list, nil
// error.
func ReadAlertsFile(stateDir string) (AlertsFile, error) {
	var af AlertsFile
	if err := readJSON(stateDir, "alerts.json", &af); err != nil {
		if os.IsNotExist(err) {
			return AlertsFile{Firing: []FiringAlert{}}, nil
		}
		return AlertsFile{}, err
	}
	if af.Firing == nil {
		af.Firing = []FiringAlert{}
	}
	return af, nil
}

// ReadAlerts reads alerts.json; a missing file means "no alerts
// firing" (empty list, nil error).
func ReadAlerts(stateDir string) ([]FiringAlert, error) {
	af, err := ReadAlertsFile(stateDir)
	if err != nil {
		return nil, err
	}
	return af.Firing, nil
}

// WriteAlerts writes alerts.json atomically (tmp + rename) so a
// concurrent /metrics scrape or API read never sees a half-written
// file. An empty list writes an empty firing array, never null.
func WriteAlerts(stateDir string, firing []FiringAlert) error {
	if firing == nil {
		firing = []FiringAlert{}
	}
	af := AlertsFile{UpdatedAt: time.Now().UTC(), Firing: firing}
	data, err := json.MarshalIndent(af, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(stateDir, ".alerts.json.tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(stateDir, "alerts.json"))
}

// HAState is the current VRRP state from ha-state.json.
type HAState struct {
	Node  string
	State string
}

// Snapshot is one controller evaluation cycle's inputs. All fields
// are values read at the start of the cycle, so Evaluate is a pure
// function of (snapshot, firstSeen, now).
type Snapshot struct {
	TierHealth         map[string]bool // P1..P4 probe health
	Active             string          // P1..P4
	DTNDepth           int
	DTNOldestAgeS      float64
	DeadmeshActive     bool
	HA                 *HAState
	PrevHA             *HAState
	OptimizerEnabled   bool
	OptimizerCandidates int
}

// AlertState is one evaluated condition: true means the condition
// holds this cycle (Firing is false until its duration elapses).
type AlertState struct {
	Alert    string
	Severity string
	Since    time.Time
	Detail   string
	Expr     string
	Firing   bool
}

type alertRule struct {
	name     string
	severity string
	for_     time.Duration
	expr     string
	cond     func(s Snapshot) (bool, string)
}

// alertRules shares names, thresholds and durations with the rendered
// Prometheus rules (ADR-026). The in-daemon evaluator and Prometheus
// must never disagree about what an alert means.
var alertRules = []alertRule{
	{
		name: "UplinkTierDown", severity: "warning", for_: 90 * time.Second,
		expr: `ngpfi_uplink_healthy{tier="P1"} == 0`,
		cond: func(s Snapshot) (bool, string) {
			if !s.TierHealth["P1"] {
				return true, "tier P1 (DePIN/NYC Wi-Fi) unhealthy"
			}
			return false, ""
		},
	},
	{
		name: "AllUplinksDown", severity: "critical", for_: 90 * time.Second,
		expr: `sum(ngpfi_uplink_healthy) == 0`,
		cond: func(s Snapshot) (bool, string) {
			for _, t := range []string{"P1", "P2", "P3", "P4"} {
				if s.TierHealth[t] {
					return false, ""
				}
			}
			return true, "no uplink tier healthy"
		},
	},
	{
		name: "DTNBacklogHigh", severity: "warning", for_: 5 * time.Minute,
		expr: `sum(dtn_queue_depth) > 100`,
		cond: func(s Snapshot) (bool, string) {
			if s.DTNDepth > 100 {
				return true, "DTN queue depth " + itoa(s.DTNDepth) + " > 100"
			}
			return false, ""
		},
	},
	{
		name: "DTNOldestBundleStale", severity: "warning", for_: 5 * time.Minute,
		expr: `dtn_oldest_bundle_age_seconds > 3600`,
		cond: func(s Snapshot) (bool, string) {
			if s.DTNOldestAgeS > 3600 {
				return true, "oldest DTN bundle is " + itoa(int(s.DTNOldestAgeS)) + "s old (> 3600s)"
			}
			return false, ""
		},
	},
	{
		name: "DeadmeshActiveWhileUplinkUp", severity: "critical", for_: 5 * time.Minute,
		expr: `ngpfi_deadmesh_active == 1 and on(instance) (ngpfi_uplink_active{tier!="P4"} == 1)`,
		cond: func(s Snapshot) (bool, string) {
			if s.DeadmeshActive && s.Active != "P4" {
				return true, "deadmesh bridge active while uplink is " + s.Active
			}
			return false, ""
		},
	},
	{
		name: "HAPromotion", severity: "info", for_: 0,
		expr: `changes(ngpfi_ha_master[5m]) > 0`,
		cond: func(s Snapshot) (bool, string) {
			if s.HA == nil || s.PrevHA == nil {
				return false, ""
			}
			if s.HA.Node != s.PrevHA.Node || s.HA.State != s.PrevHA.State {
				return true, "VRRP " + s.PrevHA.Node + " " + s.PrevHA.State + " -> " + s.HA.Node + " " + s.HA.State
			}
			return false, ""
		},
	},
	{
		name: "OptimizerNoCandidates", severity: "warning", for_: 10 * time.Minute,
		expr: `ngpfi_optimizer_enabled == 1 and on(instance) (ngpfi_optimizer_candidates == 0)`,
		cond: func(s Snapshot) (bool, string) {
			if s.OptimizerEnabled && s.OptimizerCandidates == 0 {
				return true, "optimizer enabled but no candidates found"
			}
			return false, ""
		},
	},
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// Evaluate evaluates every alert rule against one snapshot. firstSeen
// maps alert name -> first cycle the condition was seen true; it is
// read, never mutated (the caller owns it). A condition that has
// held for at least its `for` duration is Firing; one that just
// started is returned with Firing=false so the caller can keep
// counting. Conditions that do not hold are absent from the result —
// the caller clears firstSeen entries for names it no longer sees.
func Evaluate(snap Snapshot, firstSeen map[string]time.Time, now time.Time) []AlertState {
	var out []AlertState
	for _, r := range alertRules {
		ok, detail := r.cond(snap)
		if !ok {
			continue
		}
		since, seen := firstSeen[r.name]
		if !seen {
			since = now
		}
		out = append(out, AlertState{
			Alert: r.name, Severity: r.severity, Since: since,
			Detail: detail, Expr: r.expr, Firing: !now.Before(since.Add(r.for_)),
		})
	}
	return out
}
