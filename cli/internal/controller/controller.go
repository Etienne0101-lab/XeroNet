// Package controller is the Phase 5 controller plane (ADR-023): the
// inventory built from a config file, role validation, health
// aggregation over the daemon's state files, and the alert evaluator.
// It is a pure package — no daemon, no network, no side effects — so
// the CLI, the daemon loop, and the tests all share one definition of
// "healthy".
package controller

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ngpfi/cli/internal/config"
)

// InventoryNode is one node in the rendered inventory.json.
type InventoryNode struct {
	ID       string  `json:"id"`
	Role     string  `json:"role"`
	Hardware string  `json:"hardware"`
	MgmtIP   string  `json:"mgmt_ip"`
	HAPeer   *HAPeer `json:"ha,omitempty"`
}

// HAPeer carries the VRRP election parameters for a gateway in an HA
// pair (ADR-025): priority from config order (first gateway 100
// MASTER, second 90 BACKUP), no schema field (brief O-5).
type HAPeer struct {
	Priority int    `json:"priority"`
	State    string `json:"state"`
}

// HAPair is the VRRP group for a ≥2-gateway deployment.
type HAPair struct {
	VirtualIP string   `json:"virtual_ip"`
	VRID      int      `json:"vrid"`
	Members   []string `json:"members"`
}

// Inventory is the controller's view of a deployment, rendered by
// `ngpfi render` and consumed by the daemon loop and the API. The
// generated_from field names the config file it came from
// (config.SourcePath, set by config.Load).
type Inventory struct {
	Nodes         []InventoryNode `json:"nodes"`
	HAPair        *HAPair         `json:"ha_pair,omitempty"`
	GeneratedFrom string          `json:"generated_from"`
	GeneratedAt   string          `json:"generated_at"`
}

// MgmtIP returns the management IP for a node: one address per
// node in config order, 1 + index into the mgmt subnet (so gn-01,
// first in every example config, is always 10.20.99.1 — the same
// address the gateway UCI bundle already uses via its firstHost rule,
// so single-gateway deployments see no change). Exported for the
// renderer (Prometheus scrape targets) and the controller loop.
func MgmtIP(cfg *config.Config, n config.Node) string {
	idx := 0
	for i, other := range cfg.Nodes {
		if other.ID == n.ID {
			idx = i
			break
		}
	}
	ip, _, err := net.ParseCIDR(cfg.Network.MgmtSubnet)
	if err != nil {
		return ""
	}
	base := ip.To4()
	if base == nil {
		return ""
	}
	return fmt.Sprintf("%d.%d.%d.%d", base[0], base[1], base[2], base[3]+byte(1+idx))
}

// Inventory builds the inventory from a loaded config.
// BuildInventory builds the inventory from a loaded config.
func BuildInventory(cfg *config.Config) Inventory {
	inv := Inventory{GeneratedFrom: cfg.SourcePath, GeneratedAt: time.Now().UTC().Format(time.RFC3339)}
	gatewayIdx := 0
	for _, n := range cfg.Nodes {
		in := InventoryNode{
			ID: n.ID, Role: n.Role, Hardware: n.Hardware,
			MgmtIP: MgmtIP(cfg, n),
		}
		if n.Role == "gateway" {
			// HA election parameters, config order (O-5).
			pri := 100
			state := "MASTER"
			if gatewayIdx > 0 {
				pri = 90
				state = "BACKUP"
			}
			in.HAPeer = &HAPeer{Priority: pri, State: state}
			gatewayIdx++
		}
		inv.Nodes = append(inv.Nodes, in)
	}
	if gatewayIdx >= 2 {
		members := []string{}
		for _, n := range inv.Nodes {
			if n.Role == "gateway" {
				members = append(members, n.ID)
			}
		}
		inv.HAPair = &HAPair{VirtualIP: "10.20.0.1", VRID: 51, Members: members}
	}
	return inv
}

// rolePrefix is the node-id prefix required for each role.
func rolePrefix(role string) string {
	switch role {
	case "gateway":
		return "gn"
	case "mesh_backbone":
		return "mbn"
	case "edge":
		return "en"
	case "controller":
		return "cn"
	default:
		return ""
	}
}

// ValidateRoles checks the role-assignment rules (ADR-029). It
// returns warnings and hard errors separately: (a) the id-prefix rule
// and the controller-count rule are hard errors (they already hold
// for every shipped config, so no existing config regresses); (b)
// the gateway-count and mesh-backbone rules are warnings, because
// single-gateway and gateway-less topologies are legitimate for
// development and small deployments. Callers surface warnings without
// failing validation.
func ValidateRoles(cfg *config.Config) (warnings []string, errors []string) {
	byRole := map[string][]string{}
	seen := map[string]int{}
	for _, n := range cfg.Nodes {
		byRole[n.Role] = append(byRole[n.Role], n.ID)
		seen[n.ID]++
		if p := rolePrefix(n.Role); p != "" && !strings.HasPrefix(n.ID, p+"-") {
			errors = append(errors, fmt.Sprintf("node %s: id must start with %q for role %q", n.ID, p+"-", n.Role))
		}
	}
	if len(byRole["controller"]) > 1 {
		errors = append(errors, fmt.Sprintf("at most one controller node is supported, found %d (%s)", len(byRole["controller"]), strings.Join(byRole["controller"], ", ")))
	}
	switch len(byRole["gateway"]) {
	case 0:
		warnings = append(warnings, "no gateway node: uplink failover and the controller's gateway health are unavailable")
	case 1:
		// Normal: a single gateway is a valid deployment.
	default:
		if len(byRole["gateway"]) > 2 {
			errors = append(errors, fmt.Sprintf("at most two gateway nodes are supported (VRRP pair), found %d", len(byRole["gateway"])))
		}
	}
	nonController := 0
	for _, n := range cfg.Nodes {
		if n.Role != "controller" {
			nonController++
		}
	}
	if len(byRole["mesh_backbone"]) == 0 && nonController >= 2 {
		warnings = append(warnings, "no mesh_backbone node in a multi-node deployment: mesh reachability is not modelled")
	}
	return warnings, errors
}

// readJSON reads and unmarshals a JSON file from the state dir; a
// missing or corrupt file returns the error to the caller, which
// decides whether that is "absent" or "broken".
func readJSON(stateDir, name string, v interface{}) error {
	data, err := os.ReadFile(filepath.Join(stateDir, name))
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}
