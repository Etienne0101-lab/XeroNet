// Metrics collection for the daemon's /metrics endpoint (Phase 5,
// ADR-027): the ngpfi_* series the Grafana dashboards and Prometheus
// alert rules consume. Sources are the daemon's own state files —
// probe-state.json, optimizer-state.json, deadmesh-state.json,
// ha-state.json, alerts.json — plus the mesh peer table. Nothing is
// invented: a missing file omits its series (the scrape stays 200),
// a stale file is still reported as-is (staleness is the controller's
// job, ADR-029), and DTN metrics keep their frozen dtn_* names from
// Phase 4 (Store.MetricsText) — they are NOT renamed to ngpfi_dtn_*.
package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"ngpfi/cli/internal/deadmesh"
	"ngpfi/cli/internal/mesh"
	"ngpfi/cli/internal/optimizer"
)

// haState is ha-state.json (written by ngpfi-ha-notify on VRRP
// transitions; see layers/l2-router/gateway-ha/ngpfi-ha-notify.sh).
type haState struct {
	Node      string    `json:"node"`
	State     string    `json:"state"` // MASTER | BACKUP | FAULT
	VirtualIP string    `json:"virtual_ip"`
	TS        time.Time `json:"ts"`
}

// alertFile is alerts.json (written by the controller loop).
type alertFile struct {
	UpdatedAt time.Time `json:"updated_at"`
	Firing    []struct {
		Alert    string `json:"alert"`
		Severity string `json:"severity"`
		Since    string `json:"since"`
		Detail   string `json:"detail"`
	} `json:"firing"`
}

// escapeLabel escapes a Prometheus label value (backslash, double
// quote, newline) — SSIDs carry spaces and UTF-8, so this is not
// optional.
func escapeLabel(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return r.Replace(s)
}

// collectMetrics renders the ngpfi_* series from the state dir. It
// never fails the scrape: every unreadable file just omits its series
// (a comment line notes which file was missing, so an empty panel is
// diagnosable from the exposition itself). The svc argument is
// reserved for the DTN store (the DTN series come from
// Store.MetricsText in the handler, not from here).
func collectMetrics(stateDir string, svc *services) string {
	var b strings.Builder
	_ = svc

	// --- uplink state (probe-state.json) ---
	if data, err := os.ReadFile(filepath.Join(stateDir, "probe-state.json")); err == nil {
		var ps ProbeState
		if err := json.Unmarshal(data, &ps); err == nil {
			tiers := []string{"P1", "P2", "P3", "P4"}
			b.WriteString("# HELP ngpfi_uplink_healthy 1 when the tier's probes pass, 0 otherwise.\n# TYPE ngpfi_uplink_healthy gauge\n")
			b.WriteString("# HELP ngpfi_uplink_active 1 for the active tier, 0 for the others.\n# TYPE ngpfi_uplink_active gauge\n")
			b.WriteString("# HELP ngpfi_uplink_latency_ms Last probe latency per tier (-1 samples are omitted).\n# TYPE ngpfi_uplink_latency_ms gauge\n")
			for _, t := range tiers {
				tp := ps.Tiers[t]
				healthy := 0
				if tp.Health == "up" {
					healthy = 1
				}
				active := 0
				if ps.Active == t {
					active = 1
				}
				fmt.Fprintf(&b, "ngpfi_uplink_healthy{tier=%q} %d\n", t, healthy)
				fmt.Fprintf(&b, "ngpfi_uplink_active{tier=%q} %d\n", t, active)
				if tp.LatencyMs >= 0 {
					fmt.Fprintf(&b, "ngpfi_uplink_latency_ms{tier=%q} %d\n", t, tp.LatencyMs)
				}
			}
			b.WriteString("# HELP ngpfi_uplink_transitions_total Failover transitions since the daemon started.\n# TYPE ngpfi_uplink_transitions_total counter\n")
			fmt.Fprintf(&b, "ngpfi_uplink_transitions_total %d\n", ps.Transitions)
			// P1 source (DePIN vs NYC Wi-Fi, ADR-012).
			b.WriteString("# HELP ngpfi_p1_source_info 1 for the active P1 source.\n# TYPE ngpfi_p1_source_info gauge\n")
			depin, wifi := 0, 0
			if ps.P1Source == "nycwifi" {
				wifi = 1
			} else {
				depin = 1
			}
			fmt.Fprintf(&b, "ngpfi_p1_source_info{source=%q} %d\n", "depin", depin)
			fmt.Fprintf(&b, "ngpfi_p1_source_info{source=%q} %d\n", "nycwifi", wifi)
		} else {
			fmt.Fprintf(&b, "# ngpfi: probe-state.json unreadable (%v)\n", err)
		}
	} else {
		b.WriteString("# ngpfi: no probe-state.json yet (daemon has not probed)\n")
	}

	// --- optimizer (optimizer-state.json) ---
	if data, err := os.ReadFile(filepath.Join(stateDir, "optimizer-state.json")); err == nil {
		var st optimizer.State
		if err := json.Unmarshal(data, &st); err == nil {
			b.WriteString("# HELP ngpfi_optimizer_score Optimizer score 0-100 per candidate (ineligible/portal/down report 0).\n# TYPE ngpfi_optimizer_score gauge\n")
			b.WriteString("# HELP ngpfi_optimizer_selected 1 for the selected network, 0 for the rest.\n# TYPE ngpfi_optimizer_selected gauge\n")
			b.WriteString("# HELP ngpfi_optimizer_candidates Number of optimizer candidates.\n# TYPE ngpfi_optimizer_candidates gauge\n")
			b.WriteString("# HELP ngpfi_optimizer_enabled 1 when the optimizer is enabled.\n# TYPE ngpfi_optimizer_enabled gauge\n")
			cands := append([]optimizer.Scored(nil), st.Candidates...)
			sort.Slice(cands, func(i, j int) bool { return cands[i].ID < cands[j].ID })
			for _, c := range cands {
				score := c.Score
				if !c.Eligible {
					score = 0
				}
				fmt.Fprintf(&b, "ngpfi_optimizer_score{network=%q,ssid=%q,kind=%q} %.1f\n",
					escapeLabel(c.ID), escapeLabel(c.SSID), escapeLabel(string(c.Kind)), score)
				sel := 0
				if c.ID == st.Selected {
					sel = 1
				}
				fmt.Fprintf(&b, "ngpfi_optimizer_selected{network=%q,ssid=%q} %d\n",
					escapeLabel(c.ID), escapeLabel(c.SSID), sel)
			}
			fmt.Fprintf(&b, "ngpfi_optimizer_candidates %d\n", len(st.Candidates))
			enabled := 0
			if st.Enabled {
				enabled = 1
			}
			fmt.Fprintf(&b, "ngpfi_optimizer_enabled %d\n", enabled)
		} else {
			fmt.Fprintf(&b, "# ngpfi: optimizer-state.json unreadable (%v)\n", err)
		}
	} else {
		b.WriteString("# ngpfi: no optimizer-state.json yet (optimizer not run)\n")
	}

	// --- mesh peers ---
	b.WriteString("# HELP ngpfi_mesh_peers Mesh peers after the OGM purge window.\n# TYPE ngpfi_mesh_peers gauge\n")
	b.WriteString("# HELP ngpfi_mesh_peer_tq BATMAN-adv transmit quality per peer node.\n# TYPE ngpfi_mesh_peer_tq gauge\n")
	if mst, err := mesh.Load(stateDir); err == nil {
		mst.Prune(time.Now(), mesh.PurgeTimeout)
		peers := mst.Peers()
		fmt.Fprintf(&b, "ngpfi_mesh_peers %d\n", len(peers))
		seen := map[string]int{}
		for _, p := range peers {
			// One TQ sample per node id (the best transport wins).
			if tq, ok := seen[p.NodeID]; !ok || p.TQ > tq {
				seen[p.NodeID] = p.TQ
			}
		}
		ids := make([]string, 0, len(seen))
		for id := range seen {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			fmt.Fprintf(&b, "ngpfi_mesh_peer_tq{node=%q} %d\n", escapeLabel(id), seen[id])
		}
	} else {
		fmt.Fprintf(&b, "ngpfi_mesh_peers %d\n", 0)
		b.WriteString("# ngpfi: no mesh state (mesh.Load: no mesh-peers.json)\n")
	}

	// --- deadmesh (deadmesh-state.json; missing = inactive, 0) ---
	b.WriteString("# HELP ngpfi_deadmesh_active 1 while the deadmesh SOCKS5 bridge is active on P4.\n# TYPE ngpfi_deadmesh_active gauge\n")
	if dst, err := deadmesh.ReadState(stateDir); err == nil && dst.Active {
		fmt.Fprintf(&b, "ngpfi_deadmesh_active %d\n", 1)
	} else {
		fmt.Fprintf(&b, "ngpfi_deadmesh_active %d\n", 0)
	}

	// --- HA master (ha-state.json; missing = omit the series, never a
	// fake 0 — an absent file means "no HA event observed", not "no
	// master") ---
	if data, err := os.ReadFile(filepath.Join(stateDir, "ha-state.json")); err == nil {
		var hs haState
		if err := json.Unmarshal(data, &hs); err == nil && hs.Node != "" && hs.State != "" {
			b.WriteString("# HELP ngpfi_ha_master 1 for the current VRRP master node.\n# TYPE ngpfi_ha_master gauge\n")
			fmt.Fprintf(&b, "ngpfi_ha_master{node=%q,state=%q} %d\n", escapeLabel(hs.Node), escapeLabel(hs.State), 1)
		}
	}

	// --- firing alerts (alerts.json; missing = no series) ---
	if data, err := os.ReadFile(filepath.Join(stateDir, "alerts.json")); err == nil {
		var af alertFile
		if err := json.Unmarshal(data, &af); err == nil && len(af.Firing) > 0 {
			b.WriteString("# HELP ngpfi_alerts_firing 1 for each firing alert.\n# TYPE ngpfi_alerts_firing gauge\n")
			for _, a := range af.Firing {
				fmt.Fprintf(&b, "ngpfi_alerts_firing{alert=%q,severity=%q} %d\n", escapeLabel(a.Alert), escapeLabel(a.Severity), 1)
			}
		}
	}

	return b.String()
}
