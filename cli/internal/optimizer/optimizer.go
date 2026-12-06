// Package optimizer implements the NYC free mesh Wi-Fi optimizer
// (Phase 2, ADR-012): discovery, scoring, and selection of free Wi-Fi
// uplinks (NYC Mesh community nodes, LinkNYC kiosks) as a P1-class
// source alongside DePIN.
//
// Rules (ADR-012, decided):
//   - A candidate is eligible only when it is reachable, its captive
//     portal (if any) has been cleared by the operator, its signal is
//     >= -85 dBm, and its usable bandwidth is >= 256 kbps.
//   - Portal-present-but-unauthenticated is NEVER eligible: no traffic
//     is routed through it, and the auth step is surfaced to the
//     operator (CLI + optimizer-state.json, which the Phase 5 web UI
//     renders). Authentication is never bypassed, nobody else's
//     credentials are used or stored, and nothing is hardcoded.
//     Automated re-auth happens only with operator-supplied credentials
//     referenced via a secret file, and only where the network's terms
//     permit client use.
//   - Scoring is a pure function of signal, latency, loss, and usable
//     bandwidth (0-100). The selected network wins the P1 path when its
//     score exceeds the DePIN reference score (70), or whenever DePIN
//     is Down and the network is eligible. Strict-priority failover
//     (R3) and hysteresis (R4) still apply to the P1 tier as a whole;
//     the optimizer only picks which source carries P1.
//   - The optimizer never touches routing directly: it reports a
//     selection; the daemon (cli/internal/daemon) drives the routing
//     driver with the same marks/tables as the other tiers.
package optimizer

import (
	"context"
	"math"
	"sort"
	"time"
)

// Kind of free Wi-Fi network.
type Kind string

const (
	KindNYCMesh Kind = "nycmesh" // NYC Mesh community node (nycmesh.net)
	KindLinkNYC Kind = "linknyc" // NYC public free Wi-Fi (LinkNYC kiosk)
	KindOther   Kind = "other"   // any other free public Wi-Fi
)

// PortalState of a candidate network.
type PortalState string

const (
	PortalNone    PortalState = "none"    // no captive portal detected
	PortalPresent PortalState = "present" // portal detected, not authenticated
	PortalCleared PortalState = "cleared" // portal authenticated by the operator
)

// Candidate is one discovered free Wi-Fi network.
type Candidate struct {
	ID            string      `json:"id"`              // stable id, e.g. "nycmesh-1234"
	SSID          string      `json:"ssid"`            // broadcast SSID
	BSSID         string      `json:"bssid,omitempty"` // strongest BSS MAC (from `iw scan`)
	Kind          Kind        `json:"kind"`            // nycmesh | linknyc | other
	Up            bool        `json:"up"`              // network is up (sim: injector state; `iw` scan: visible means up)
	SignalDBm     int         `json:"signal_dbm"`      // e.g. -55
	LatencyMs     int         `json:"latency_ms"`      // measured RTT to a probe anchor
	LossPct       float64     `json:"loss_pct"`        // measured packet loss, 0-100
	BandwidthKbps int         `json:"bandwidth_kbps"`  // usable bandwidth, lightweight probe
	Portal        PortalState `json:"portal"`          // none | present | cleared
	Attached      bool        `json:"attached"`        // daemon is attached to this network
}

// Scored is a candidate with its optimizer score and eligibility.
type Scored struct {
	Candidate
	Score    float64 `json:"score"`    // 0-100
	Eligible bool    `json:"eligible"` // false means never selected
	Reason   string  `json:"reason"`   // why eligible / why not
}

// DepinReferenceScore is the score a NYC Wi-Fi candidate must beat to
// take the P1 path from a healthy DePIN uplink (ADR-012). DePIN is the
// default P1 source; free Wi-Fi wins P1 only when it is clearly better,
// or when DePIN is Down.
const DepinReferenceScore = 70.0

// Eligibility floors (ADR-012).
const (
	MinSignalDBm     = -85 // weaker than this is unusable
	MinBandwidthKbps = 256 // below this is not a real uplink
)

// Score rates one candidate 0-100 from signal (30), latency (25),
// loss (15), and usable bandwidth (30). Pure function, no I/O.
// Portal-present and down candidates score 0: they are never
// eligible, and the score must not hide that.
func Score(c Candidate) float64 {
	if c.Portal == PortalPresent || !c.Up {
		return 0
	}
	signal := clamp(float64(c.SignalDBm+90)/60.0, 0, 1) * 30
	latency := clamp(float64(500-c.LatencyMs)/480.0, 0, 1) * 25
	loss := clamp(1-c.LossPct/100.0, 0, 1) * 15
	bw := math.Sqrt(clamp(float64(c.BandwidthKbps-100)/49900.0, 0, 1)) * 30
	return signal + latency + loss + bw
}

// Eligible reports whether a candidate may carry traffic, and why not.
func Eligible(c Candidate) (bool, string) {
	switch {
	case !c.Up:
		return false, "network down"
	case c.Portal == PortalPresent:
		return false, "captive portal present — complete authentication, then run: ngpfi optimizer portal-clear " + c.ID + "; traffic is never routed through an unauthenticated portal"
	case c.SignalDBm < MinSignalDBm:
		return false, "signal too weak"
	case c.BandwidthKbps < MinBandwidthKbps:
		return false, "usable bandwidth below 256 kbps"
	default:
		return true, "eligible"
	}
}

// Rank scores every candidate and sorts best-first. Ties break
// deterministically: nycmesh > linknyc > other, then SSID, then ID.
func Rank(cands []Candidate) []Scored {
	out := make([]Scored, 0, len(cands))
	for _, c := range cands {
		eligible, reason := Eligible(c)
		out = append(out, Scored{Candidate: c, Score: Score(c), Eligible: eligible, Reason: reason})
	}
	kindRank := map[Kind]int{KindNYCMesh: 0, KindLinkNYC: 1, KindOther: 2}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		if kindRank[out[i].Kind] != kindRank[out[j].Kind] {
			return kindRank[out[i].Kind] < kindRank[out[j].Kind]
		}
		if out[i].SSID != out[j].SSID {
			return out[i].SSID < out[j].SSID
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Select returns the best eligible candidate, or false when none is
// eligible (portal-blocked, too weak, or nothing found).
func Select(cands []Candidate) (Scored, bool) {
	for _, s := range Rank(cands) {
		if s.Eligible {
			return s, true
		}
	}
	return Scored{}, false
}

// WinsP1 reports whether a selected Wi-Fi candidate should carry the
// P1 path instead of DePIN: it wins when DePIN is down (it is the only
// P1 source left) or when its score beats the DePIN reference score.
func WinsP1(selected Scored, depinDown bool) bool {
	if !selected.Eligible {
		return false
	}
	return depinDown || selected.Score > DepinReferenceScore
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// PortalAction is surfaced to the operator when a discovered network
// needs authentication before it can carry traffic. It is written to
// optimizer-state.json for the Phase 5 web UI to render, and printed
// by `ngpfi optimizer status`.
type PortalAction struct {
	NetworkID string `json:"network"`
	SSID      string `json:"ssid"`
	Action    string `json:"action"`
}

// State is the optimizer state file (optimizer-state.json) — the JSON
// hook the Phase 5 dashboards/alerts consume. It is written by the
// daemon every cycle and read by `ngpfi optimizer status`.
type State struct {
	UpdatedAt time.Time `json:"updated_at"`
	Enabled   bool      `json:"enabled"`
	Interface string    `json:"interface"`
	// Selected is the attached network's stable ID ("" when none).
	Selected     string            `json:"selected"`
	SelectedSSID string            `json:"selected_ssid"`
	Decision     string            `json:"decision"`
	PortalAction *PortalAction     `json:"portal_action_required,omitempty"`
	Candidates   []Scored          `json:"candidates"`
	Attestations map[string]string `json:"portal_attestations,omitempty"` // network id -> RFC3339 operator attestation
}

// Scanner discovers and attaches to free Wi-Fi networks. Two backends:
// Sim (fault-injector HTTP API, used by the sim harness and chaos
// tests) and IW (`iw` scan + `wpa_cli` attach, used on a real gateway).
// The scanner never handles credentials: network blocks live in the
// operator's secret file and are provisioned by the installer.
type Scanner interface {
	Name() string
	Scan(ctx context.Context) ([]Candidate, error)
	Attach(ctx context.Context, id string) error
	Detach(ctx context.Context, id string) error
	// PortalState reports the current portal state of a network.
	PortalState(ctx context.Context, id string) (PortalState, error)
	// ClearPortal records that the operator completed the portal
	// authentication for a network. In the sim backend this clears the
	// modelled portal; on a real gateway it records the operator's
	// attestation and the daemon re-verifies with a 204 check.
	ClearPortal(ctx context.Context, id string) error
}
