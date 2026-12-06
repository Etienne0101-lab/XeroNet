package controller

import (
	"fmt"
	"time"

	"ngpfi/cli/internal/config"
	"ngpfi/cli/internal/deadmesh"
	"ngpfi/cli/internal/mesh"
	"ngpfi/cli/internal/optimizer"
)

// NodeHealth is one node's health entry. State is ok | degraded |
// unreachable | stale. The health is honest about what it knows:
// a remote node with no mesh evidence is "unreachable (no agent
// protocol — Phase 6)", never invented as healthy (ADR-029).
type NodeHealth struct {
	ID       string     `json:"id"`
	Role     string     `json:"role"`
	State    string     `json:"state"`
	Detail   string     `json:"detail"`
	LastSeen *time.Time `json:"last_seen,omitempty"`
}

// HealthReport is the aggregated health of a deployment.
type HealthReport struct {
	Provisioned bool         `json:"provisioned"`
	Overall     string       `json:"overall"` // ok | degraded
	Nodes       []NodeHealth `json:"nodes"`
	UpdatedAt   time.Time    `json:"updated_at"`
}

// probeStateFile mirrors daemon.ProbeState for reading
// probe-state.json without importing the daemon package (the daemon
// imports this package for its loop; the reverse would be a cycle).
type probeStateFile struct {
	UpdatedAt time.Time `json:"updated_at"`
	Active    string    `json:"active"`
	P1Source  string    `json:"p1_source"`
	P1SourceScore float64 `json:"p1_source_score,omitempty"`
	Transitions int     `json:"transitions"`
	DTNEnabled bool    `json:"dtn_enabled"`
	Tiers     map[string]struct {
		Health    string `json:"health"`
		LatencyMs int    `json:"latency_ms"`
	} `json:"tiers"`
}

// haStateFile mirrors daemon.haState (ha-state.json).
type haStateFile struct {
	Node      string    `json:"node"`
	State     string    `json:"state"`
	VirtualIP string    `json:"virtual_ip"`
	TS        time.Time `json:"ts"`
}

// Aggregate reads the daemon's state files and produces a health
// report. cfg is the loaded deployment config (nil when unprovisioned
// — see below); localID is this host's node id ("" when unknown);
// probeInterval is the configured probe interval (0 = 30 s).
//
// Attribution rule (brief §2, O-8): probe-state.json describes the
// host the daemon runs on. It is attributed to localID when given,
// else to the single gateway, else to the first gateway. Remote nodes
// are judged only on mesh evidence: a peer-table entry means
// reachable, anything else is unreachable (never a fake "ok").
//
// Stale rule: a probe-state older than 3× the probe interval is
// stale, and the local node reports "stale". A missing probe-state
// is also stale (daemon has not probed yet) — except that a missing
// probe-state with no config at all means unprovisioned (exit 3),
// handled by the caller from HealthReport.Provisioned == false.
func Aggregate(stateDir string, cfg *config.Config, localID string, probeInterval time.Duration) HealthReport {
	rep := HealthReport{Provisioned: cfg != nil, Overall: "ok", Nodes: []NodeHealth{}, UpdatedAt: time.Now().UTC()}
	if cfg == nil {
		rep.Overall = "degraded"
		return rep
	}
	if probeInterval <= 0 {
		probeInterval = 30 * time.Second
	}

	// Local node: localID, else single gateway, else first gateway.
	local := localID
	if local == "" {
		gateways := []string{}
		for _, n := range cfg.Nodes {
			if n.Role == "gateway" {
				gateways = append(gateways, n.ID)
			}
		}
		if len(gateways) >= 1 {
			local = gateways[0]
		}
	}

	// Read the state files (all optional).
	var ps probeStateFile
	psErr := readJSON(stateDir, "probe-state.json", &ps)
	var opt optimizer.State
	_ = readJSON(stateDir, "optimizer-state.json", &opt)
	var ha haStateFile
	haErr := readJSON(stateDir, "ha-state.json", &ha)
	var al AlertsFile
	_ = readJSON(stateDir, "alerts.json", &al)
	// DTN backlog is an alert (DTNBacklogHigh), not a health state —
	// it does not change Overall here. Deadmesh state is read for the
	// policy-violation check below.
	dst, _ := deadmesh.ReadState(stateDir)
	peerByID := map[string]mesh.Peer{}
	if mst, err := mesh.Load(stateDir); err == nil {
		mst.Prune(time.Now(), mesh.PurgeTimeout)
		for _, p := range mst.Peers() {
			if _, ok := peerByID[p.NodeID]; !ok {
				peerByID[p.NodeID] = p
			}
		}
	}

	now := time.Now().UTC()
	for _, n := range cfg.Nodes {
		nh := NodeHealth{ID: n.ID, Role: n.Role}
		switch {
		case n.ID == local:
			// Local node: probe-state is the source of truth.
			switch {
			case psErr != nil:
				nh.State = "stale"
				nh.Detail = "no probe-state.json yet (daemon has not probed)"
				rep.Overall = "degraded"
			case now.Sub(ps.UpdatedAt) > 3*probeInterval:
				nh.State = "stale"
				nh.Detail = fmt.Sprintf("probe-state.json is %s old (probe interval %s)", now.Sub(ps.UpdatedAt).Round(time.Second), probeInterval)
				rep.Overall = "degraded"
			case ps.Active == "P4":
				nh.State = "degraded"
				dtnState := "inactive"
				if ps.DTNEnabled {
					dtnState = "active"
				}
				nh.Detail = "uplink P4 (deadmesh/LoRa); DTN " + dtnState
				rep.Overall = "degraded"
			default:
				nh.State = "ok"
				src := ps.P1Source
				if ps.Active == "P1" && src != "" {
					src = " via " + src
				} else {
					src = ""
				}
				nh.Detail = fmt.Sprintf("uplink %s%s, %d transition(s)", ps.Active, src, ps.Transitions)
			}
			// HA event (if any) is appended for gateway nodes.
			if n.Role == "gateway" && haErr == nil && ha.Node != "" {
				nh.Detail += fmt.Sprintf("; HA %s %s since %s", ha.Node, ha.State, ha.TS.Format(time.RFC3339))
			}
		case peerByID[n.ID].NodeID != "":
			p := peerByID[n.ID]
			nh.State = "ok"
			nh.Detail = fmt.Sprintf("mesh peer via %s, TQ %d", p.Transport, p.TQ)
			ls := p.LastSeen
			nh.LastSeen = &ls
		default:
			nh.State = "unreachable"
			nh.Detail = "no mesh evidence (no agent protocol — Phase 6)"
			rep.Overall = "degraded"
		}
		rep.Nodes = append(rep.Nodes, nh)
	}

	// Firing critical alerts degrade the deployment.
	for _, a := range al.Firing {
		if a.Severity == "critical" {
			rep.Overall = "degraded"
			break
		}
	}
	// A deadmesh bridge that is active while a tier is up is a policy
	// violation (ADR-021) — degrade, and say so in the report.
	if dst.Active && dst.ActiveTier != "P4" {
		rep.Overall = "degraded"
	}
	return rep
}
