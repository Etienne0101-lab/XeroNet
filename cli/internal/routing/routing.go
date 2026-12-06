// Package routing switches the active uplink path. Two drivers share
// one interface:
//
//   - ModelDriver writes a routing-model.json file under the state dir
//     (sim harness, sandbox, and anywhere without CAP_NET_ADMIN). The
//     model is the source of truth chaos tests assert against.
//   - IPDriver performs the real switch on a gateway: it installs the
//     static fwmark -> table rules once (idempotent), then on every
//     switch replaces the default route in the main table AND mirrors
//     it into the active tier's table. Per-table default routes are
//     how policy routing actually moves traffic; the fwmark rules let
//     the prober (and, later, nftables marks) address a tier directly.
//
// Honest limits (ADR-013): the rendered nftables ruleset does not mark
// packets today, so the fwmark rules alone do not move traffic — the
// default-route switch is what moves it. P4 (deadmesh/LoRa) has no IP
// default route: it is a SOCKS5 bridge + DTN queue (Phase 4), so
// SetActive(P4) installs only the fwmark rule and records the switch;
// traffic to the Internet while on P4 goes through the DTN queue and
// the deadmesh bridge, not a kernel default route. `ip` commands need
// CAP_NET_ADMIN; in this sandbox they fail with EPERM, which the
// daemon logs and continues past (degraded) — the model driver is the
// gate evidence path, per ADR-005.
package routing

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"ngpfi/cli/internal/failover"
)

// TierRoute is the policy-routing identity of one tier (§14.3).
type TierRoute struct {
	Table string // iproute2 table name
	Mark  string // fwmark, e.g. "0x1"
	Prio  int    // ip rule priority
}

// Routes maps every tier to its table/mark/priority.
var Routes = map[failover.Tier]TierRoute{
	failover.P1: {Table: "depin", Mark: "0x1", Prio: 101},
	failover.P2: {Table: "tvws", Mark: "0x2", Prio: 102},
	failover.P3: {Table: "cell", Mark: "0x3", Prio: 103},
	failover.P4: {Table: "lora", Mark: "0x4", Prio: 104},
}

// Driver switches the active path.
type Driver interface {
	Name() string
	// SetActive switches traffic to tier via iface ("" when the tier
	// has no IP interface, e.g. P4 deadmesh).
	SetActive(ctx context.Context, tier failover.Tier, iface string) error
	// Current reports the last switch this driver performed.
	Current() (tier failover.Tier, iface, table, mark string)
}

// Model is the routing-model.json content.
type Model struct {
	UpdatedAt  time.Time `json:"updated_at"`
	Driver     string    `json:"driver"`
	ActiveTier string    `json:"active_tier"`
	Table      string    `json:"table"`
	Mark       string    `json:"mark"`
	Iface      string    `json:"iface"`
	Note       string    `json:"note,omitempty"`
}

// ModelDriver records switches in routing-model.json. It never touches
// the kernel, so it runs anywhere — including this sandbox.
type ModelDriver struct {
	StateDir string
	current  Model
	loaded   bool
}

func (d *ModelDriver) Name() string { return "sim" }

func (d *ModelDriver) Path() string { return filepath.Join(d.StateDir, "routing-model.json") }

func (d *ModelDriver) SetActive(ctx context.Context, tier failover.Tier, iface string) error {
	_ = ctx
	r := Routes[tier]
	m := Model{
		UpdatedAt:  time.Now().UTC(),
		Driver:     "sim",
		ActiveTier: fmt.Sprintf("P%d", int(tier)),
		Table:      r.Table,
		Mark:       r.Mark,
		Iface:      iface,
	}
	if tier == failover.P4 {
		m.Note = "P4 deadmesh has no IP default route; traffic goes via the DTN queue + deadmesh bridge (Phase 4)"
	}
	if err := os.MkdirAll(d.StateDir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(d.Path(), data, 0o644); err != nil {
		return err
	}
	d.current = m
	d.loaded = true
	return nil
}

func (d *ModelDriver) Current() (failover.Tier, string, string, string) {
	if !d.loaded {
		if data, err := os.ReadFile(d.Path()); err == nil {
			var m Model
			if json.Unmarshal(data, &m) == nil {
				d.current = m
				d.loaded = true
			}
		}
	}
	if !d.loaded {
		return failover.P1, "", Routes[failover.P1].Table, Routes[failover.P1].Mark
	}
	tier, _ := failover.ParseTier(d.current.ActiveTier)
	return tier, d.current.Iface, d.current.Table, d.current.Mark
}

// --- IP driver ------------------------------------------------------------

// Runner executes an `ip` command; tests inject a fake.
type Runner interface {
	Run(ctx context.Context, args ...string) (string, error)
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "ip", args...).Output()
	return string(out), err
}

// IPDriver performs the real switch with `ip rule` / `ip route`.
// Gateway discovery: the next-hop for an interface is read from its
// current main-table default route (`ip route show default dev
// <iface>`); when the interface has no gateway (point-to-point) the
// default route is device-only.
type IPDriver struct {
	Runner   Runner
	gateways map[string]string // iface -> gateway ("" = dev-only), cached
	rulesOK  bool
	current  Model
}

func (d *IPDriver) Name() string { return "ip" }

func (d *IPDriver) runner() Runner {
	if d.Runner != nil {
		return d.Runner
	}
	return execRunner{}
}

var viaRe = regexp.MustCompile(`\bvia\s+(\S+)`)

// gatewayFor returns the next-hop for iface, "" when dev-only.
func (d *IPDriver) gatewayFor(ctx context.Context, iface string) (string, error) {
	if d.gateways == nil {
		d.gateways = map[string]string{}
	}
	if gw, ok := d.gateways[iface]; ok {
		return gw, nil
	}
	out, err := d.runner().Run(ctx, "route", "show", "default", "dev", iface)
	if err != nil {
		// No default route via this interface (yet): dev-only.
		d.gateways[iface] = ""
		return "", nil
	}
	gw := ""
	if m := viaRe.FindStringSubmatch(out); m != nil {
		gw = m[1]
	}
	d.gateways[iface] = gw
	return gw, nil
}

// ensureRules installs the static fwmark -> table rules once.
// Idempotent: a rule already present is skipped.
func (d *IPDriver) ensureRules(ctx context.Context) error {
	if d.rulesOK {
		return nil
	}
	shown, err := d.runner().Run(ctx, "rule", "show")
	if err != nil {
		return fmt.Errorf("ip rule show failed (need CAP_NET_ADMIN?): %w", err)
	}
	for _, tier := range failover.AllTiers {
		r := Routes[tier]
		want := fmt.Sprintf("fwmark %s lookup %s", r.Mark, r.Table)
		if strings.Contains(shown, want) {
			continue
		}
		if _, err := d.runner().Run(ctx, "rule", "add", "prio", fmt.Sprint(r.Prio),
			"fwmark", r.Mark, "lookup", r.Table); err != nil {
			return fmt.Errorf("ip rule add fwmark %s lookup %s failed: %w", r.Mark, r.Table, err)
		}
	}
	d.rulesOK = true
	return nil
}

// SetActive switches the default route to iface (main table + active
// tier table). P4 has no IP interface: only the fwmark rule is
// installed and the switch is recorded.
func (d *IPDriver) SetActive(ctx context.Context, tier failover.Tier, iface string) error {
	if err := d.ensureRules(ctx); err != nil {
		return err
	}
	r := Routes[tier]
	d.current = Model{UpdatedAt: time.Now().UTC(), Driver: "ip",
		ActiveTier: fmt.Sprintf("P%d", int(tier)), Table: r.Table, Mark: r.Mark, Iface: iface}
	if tier == failover.P4 || iface == "" {
		d.current.Note = "no IP default route for this tier (DTN queue / deadmesh bridge own the path)"
		return nil
	}
	gw, err := d.gatewayFor(ctx, iface)
	if err != nil {
		return err
	}
	routeArgs := []string{"route", "replace", "default"}
	if gw != "" {
		routeArgs = append(routeArgs, "via", gw)
	}
	routeArgs = append(routeArgs, "dev", iface)
	if _, err := d.runner().Run(ctx, routeArgs...); err != nil {
		return fmt.Errorf("ip route replace default dev %s failed: %w", iface, err)
	}
	tableArgs := append([]string{}, routeArgs...)
	tableArgs = append(tableArgs, "table", r.Table)
	if _, err := d.runner().Run(ctx, tableArgs...); err != nil {
		return fmt.Errorf("ip route replace default dev %s table %s failed: %w", iface, r.Table, err)
	}
	return nil
}

func (d *IPDriver) Current() (failover.Tier, string, string, string) {
	tier, _ := failover.ParseTier(d.current.ActiveTier)
	if tier == 0 {
		tier = failover.P1
	}
	return tier, d.current.Iface, d.current.Table, d.current.Mark
}
