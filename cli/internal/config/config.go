// Package config loads an NGP-FI YAML config, validates it against the JSON
// Schema, and applies the semantic (cross-field) checks from spec §6.3:
// unknown keys are rejected by the schema validator; contradictions such as
// power.mode=acca with no rootable node, a depin uplink with no DePIN adapter
// config, and resale without legal.authorization_ref are rejected here.
package config

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"ngpfi/cli/internal/schema"
)

// Config is the top-level NGP-FI configuration (§6.3).
type Config struct {
	// SourcePath is the path the config was loaded from (set by
	// Load/LoadBytes). It is NOT part of the schema — it identifies the
	// file the rendered inventory/playbook were generated from
	// (Phase 5, ADR-028).
	SourcePath string `yaml:"-" json:"-"`

	Version  int      `yaml:"version" json:"version"`
	Network  Network  `yaml:"network" json:"network"`
	Nodes    []Node   `yaml:"nodes" json:"nodes"`
	Uplink   Uplink   `yaml:"uplink" json:"uplink"`
	Security Security `yaml:"security" json:"security"`
	Power    Power    `yaml:"power" json:"power"`
	Legal    *Legal   `yaml:"legal,omitempty" json:"legal,omitempty"`
}

type Network struct {
	MeshSubnet    string `yaml:"mesh_subnet" json:"mesh_subnet"`
	ClientPool    string `yaml:"client_pool" json:"client_pool"`
	ServiceSubnet string `yaml:"service_subnet" json:"service_subnet"`
	MgmtSubnet    string `yaml:"mgmt_subnet" json:"mgmt_subnet"`
	DNS           DNS    `yaml:"dns" json:"dns"`
}

type DNS struct {
	LocalDomain string   `yaml:"local_domain" json:"local_domain"`
	Upstream    []string `yaml:"upstream" json:"upstream"`
}

type Node struct {
	ID         string            `yaml:"id" json:"id"`
	Role       string            `yaml:"role" json:"role"`
	Roles      []string          `yaml:"roles,omitempty" json:"roles,omitempty"`
	Hardware   string            `yaml:"hardware" json:"hardware"`
	Rootable   bool              `yaml:"rootable,omitempty" json:"rootable,omitempty"`
	Uplinks    []string          `yaml:"uplinks,omitempty" json:"uplinks,omitempty"`
	Interfaces map[string]string `yaml:"interfaces,omitempty" json:"interfaces,omitempty"`
	Radios     []string          `yaml:"radios,omitempty" json:"radios,omitempty"`
	Services   []string          `yaml:"services,omitempty" json:"services,omitempty"`
}

type Uplink struct {
	Failover      string              `yaml:"failover" json:"failover"`
	ProbeInterval int                 `yaml:"probe_interval_s" json:"probe_interval_s"`
	DownThreshold int                 `yaml:"down_threshold" json:"down_threshold"`
	UpThreshold   int                 `yaml:"up_threshold" json:"up_threshold"`
	DTNOnP4       bool                `yaml:"dtn_on_p4" json:"dtn_on_p4"`
	Providers     map[string]Provider `yaml:"providers,omitempty" json:"providers,omitempty"`
	Optimizer     *Optimizer          `yaml:"optimizer,omitempty" json:"optimizer,omitempty"`
}

// Optimizer configures the NYC free mesh Wi-Fi optimizer (Phase 2,
// ADR-012). Credentials are referenced by secret-file path only, never
// as values in config or rendered artifacts.
type Optimizer struct {
	Enabled           bool   `yaml:"enabled" json:"enabled"`
	WiFiInterface     string `yaml:"wifi_interface,omitempty" json:"wifi_interface,omitempty"`
	PortalAutoAuth    bool   `yaml:"portal_auto_auth,omitempty" json:"portal_auto_auth,omitempty"`
	CredentialsSecret string `yaml:"credentials_secret,omitempty" json:"credentials_secret,omitempty"`
}

type Provider struct {
	Adapter   string `yaml:"adapter" json:"adapter"`
	Endpoint  string `yaml:"endpoint,omitempty" json:"endpoint,omitempty"`
	Interface string `yaml:"interface,omitempty" json:"interface,omitempty"`
	Device    string `yaml:"device,omitempty" json:"device,omitempty"`
	APN       string `yaml:"apn,omitempty" json:"apn,omitempty"`
	Database  string `yaml:"database,omitempty" json:"database,omitempty"`
}

type Security struct {
	Reticulum struct {
		Enabled      bool   `yaml:"enabled" json:"enabled"`
		IdentityPath string `yaml:"identity_path,omitempty" json:"identity_path,omitempty"`
	} `yaml:"reticulum" json:"reticulum"`
	FirewallDefault  string `yaml:"firewall_default" json:"firewall_default"`
	WireguardOverlay string `yaml:"wireguard_overlay,omitempty" json:"wireguard_overlay,omitempty"`
}

type Power struct {
	Mode string `yaml:"mode" json:"mode"`
	ACCA *ACCA  `yaml:"acca,omitempty" json:"acca,omitempty"`
}

type ACCA struct {
	PausePct  int `yaml:"pause_pct" json:"pause_pct"`
	ResumePct int `yaml:"resume_pct" json:"resume_pct"`
}

type Legal struct {
	Resale           bool   `yaml:"resale,omitempty" json:"resale,omitempty"`
	AuthorizationRef string `yaml:"authorization_ref,omitempty" json:"authorization_ref,omitempty"`
	Jurisdiction     string `yaml:"jurisdiction,omitempty" json:"jurisdiction,omitempty"`
}

// ValidationError carries every validation failure; exit code 2 (§6.1).
type ValidationError struct {
	Errors []string
}

func (e *ValidationError) Error() string {
	return "config validation failed:\n  - " + strings.Join(e.Errors, "\n  - ")
}

// Load reads path, validates it, and returns the parsed config.
// The returned Raw map is the YAML decoded as generic JSON values (used by
// render to stay byte-faithful to the input document).
func Load(path string) (*Config, map[string]interface{}, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("cannot read config %q: %w", path, err)
	}
	return LoadBytes(raw, path)
}

// LoadBytes validates in-memory YAML bytes (used by tests and `render`).
func LoadBytes(raw []byte, name string) (*Config, map[string]interface{}, error) {
	var generic interface{}
	if err := yaml.Unmarshal(raw, &generic); err != nil {
		return nil, nil, &ValidationError{Errors: []string{fmt.Sprintf("%s: YAML parse error: %v", name, err)}}
	}
	doc, ok := generic.(map[string]interface{})
	if !ok {
		return nil, nil, &ValidationError{Errors: []string{fmt.Sprintf("%s: top level must be a mapping", name)}}
	}
	// YAML.v3 decodes nested maps as map[string]interface{} already.
	jsonBytes, err := json.Marshal(normalize(doc))
	if err != nil {
		return nil, nil, fmt.Errorf("internal: cannot re-encode config: %w", err)
	}
	var jsonDoc map[string]interface{}
	dec := json.NewDecoder(strings.NewReader(string(jsonBytes)))
	dec.UseNumber()
	if err := dec.Decode(&jsonDoc); err != nil {
		return nil, nil, fmt.Errorf("internal: cannot decode config JSON: %w", err)
	}

	sch, err := schema.Load()
	if err != nil {
		return nil, nil, err
	}
	var errs []string
	if bad := sch.UnsupportedKeywords(); len(bad) > 0 {
		errs = append(errs, fmt.Sprintf("schema uses unimplemented keywords: %v (extend the validator first, ADR-002)", bad))
	}
	errs = append(errs, sch.Validate(jsonDoc)...)

	var cfg Config
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		errs = append(errs, fmt.Sprintf("typed decode error: %v", err))
	} else {
		errs = append(errs, semanticChecks(&cfg)...)
	}
	if len(errs) > 0 {
		return nil, nil, &ValidationError{Errors: errs}
	}
	cfg.SourcePath = name
	return &cfg, jsonDoc, nil
}

// normalize converts yaml.v3's map[interface{}] leftovers (none in v3, but
// defensive) into plain JSON-friendly values.
func normalize(v interface{}) interface{} {
	switch t := v.(type) {
	case map[string]interface{}:
		out := make(map[string]interface{}, len(t))
		for k, val := range t {
			out[k] = normalize(val)
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(t))
		for i, val := range t {
			out[i] = normalize(val)
		}
		return out
	default:
		return v
	}
}

// semanticChecks implements the cross-field rules from §6.3 / §7.5.
func semanticChecks(cfg *Config) []string {
	var errs []string
	if cfg.Version != 1 {
		errs = append(errs, "version: must be 1")
	}

	// Subnets must be valid CIDRs. The mesh /16 intentionally contains the
	// /24 pools (§14.1), so the rules are: pools must not overlap each
	// other, and each pool must sit inside the mesh subnet.
	subnets := map[string]string{
		"network.mesh_subnet":    cfg.Network.MeshSubnet,
		"network.client_pool":    cfg.Network.ClientPool,
		"network.service_subnet": cfg.Network.ServiceSubnet,
		"network.mgmt_subnet":    cfg.Network.MgmtSubnet,
	}
	parsed := map[string]*net.IPNet{}
	for name, cidr := range subnets {
		_, ipnet, err := net.ParseCIDR(cidr)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %q is not a valid CIDR: %v", name, cidr, err))
			continue
		}
		parsed[name] = ipnet
	}
	pools := []string{"network.client_pool", "network.service_subnet", "network.mgmt_subnet"}
	for i := 0; i < len(pools); i++ {
		for j := i + 1; j < len(pools); j++ {
			a, b := parsed[pools[i]], parsed[pools[j]]
			if a == nil || b == nil {
				continue
			}
			if a.Contains(b.IP) || b.Contains(a.IP) {
				errs = append(errs, fmt.Sprintf("%s (%s) overlaps %s (%s)", pools[i], subnets[pools[i]], pools[j], subnets[pools[j]]))
			}
		}
	}
	if mesh := parsed["network.mesh_subnet"]; mesh != nil {
		for _, p := range pools {
			if pool := parsed[p]; pool != nil && !mesh.Contains(pool.IP) {
				errs = append(errs, fmt.Sprintf("%s (%s) is not inside network.mesh_subnet (%s)", p, subnets[p], subnets["network.mesh_subnet"]))
			}
		}
	}

	// Nodes: unique IDs, ID prefix must match role, gateway needs uplinks.
	seen := map[string]bool{}
	rolePrefix := map[string]string{"edge": "en-", "mesh_backbone": "mbn-", "gateway": "gn-", "controller": "cn-"}
	anyRootable := false
	needsProvider := map[string]bool{}
	for _, n := range cfg.Nodes {
		if seen[n.ID] {
			errs = append(errs, fmt.Sprintf("nodes: duplicate node id %q", n.ID))
		}
		seen[n.ID] = true
		if prefix, ok := rolePrefix[n.Role]; ok && !strings.HasPrefix(n.ID, prefix) {
			errs = append(errs, fmt.Sprintf("nodes.%s: id %q does not match role %q (expected prefix %q)", n.ID, n.ID, n.Role, prefix))
		}
		for _, extra := range n.Roles {
			if _, ok := rolePrefix[extra]; !ok {
				errs = append(errs, fmt.Sprintf("nodes.%s: unknown collapsed role %q", n.ID, extra))
			}
			if extra == n.Role {
				errs = append(errs, fmt.Sprintf("nodes.%s: collapsed roles list repeats primary role %q", n.ID, extra))
			}
		}
		if n.Rootable {
			anyRootable = true
		}
		if n.Role == "gateway" && len(n.Uplinks) == 0 {
			errs = append(errs, fmt.Sprintf("nodes.%s: gateway role requires at least one uplink", n.ID))
		}
		if n.Role == "gateway" && len(n.Interfaces) > 0 {
			for _, iface := range []string{"wan", "lan", "mesh", "mgmt"} {
				if _, ok := n.Interfaces[iface]; !ok {
					errs = append(errs, fmt.Sprintf("nodes.%s: gateway interfaces missing %q (want wan/lan/mesh/mgmt)", n.ID, iface))
				}
			}
		}
		if n.Role == "edge" && n.Hardware != "android-arm64" {
			errs = append(errs, fmt.Sprintf("nodes.%s: edge role requires hardware android-arm64, got %q", n.ID, n.Hardware))
		}
		for _, u := range n.Uplinks {
			needsProvider[u] = true
		}
	}

	// Every uplink type in use needs an adapter config (§6.3).
	for u := range needsProvider {
		if cfg.Uplink.Providers == nil {
			errs = append(errs, fmt.Sprintf("uplink.providers: uplink %q is used but no providers block is configured", u))
			break
		}
		if _, ok := cfg.Uplink.Providers[u]; !ok {
			errs = append(errs, fmt.Sprintf("uplink.providers: uplink %q is used but no %q adapter config is present", u, u))
		}
	}

	// ACCA power mode requires a rootable node.
	if cfg.Power.Mode == "acca" {
		if cfg.Power.ACCA == nil {
			errs = append(errs, "power.acca: power.mode acca requires acca.pause_pct/resume_pct")
		} else if cfg.Power.ACCA.PausePct <= cfg.Power.ACCA.ResumePct {
			errs = append(errs, "power.acca: pause_pct must be greater than resume_pct")
		}
		if !anyRootable {
			errs = append(errs, "power.mode: acca requires at least one node with rootable: true")
		}
	}

	// Uplink thresholds sanity.
	if cfg.Uplink.ProbeInterval <= 0 {
		errs = append(errs, "uplink.probe_interval_s: must be positive")
	}
	if cfg.Uplink.DownThreshold < 1 || cfg.Uplink.UpThreshold < 1 {
		errs = append(errs, "uplink: down_threshold and up_threshold must be >= 1")
	}

	// Legal guardrail (§7.5): resale requires an authorization reference.
	if cfg.Legal != nil && cfg.Legal.Resale && strings.TrimSpace(cfg.Legal.AuthorizationRef) == "" {
		errs = append(errs, "legal: resale: true requires legal.authorization_ref (resale of a residential line without authorization is out of scope)")
	}
	return errs
}

// Warnings returns non-fatal advisories for a valid config. Warnings
// never fail `ngpfi validate` (exit 0) but are printed, so an operator
// sees them before deploying.
func Warnings(cfg *Config) []string {
	var warns []string
	if o := cfg.Uplink.Optimizer; o != nil {
		// Portal auto-auth without a credentials secret file: warn, do
		// not fail — unless the config also declares resale, in which
		// case the resale rule above already fails validation (ADR-012).
		if o.PortalAutoAuth && strings.TrimSpace(o.CredentialsSecret) == "" {
			warns = append(warns, "uplink.optimizer: portal_auto_auth is enabled but no credentials_secret file is configured — automated re-auth stays disabled until an operator-supplied secret file is referenced (see docs/legal-compliance.md)")
		}
		if o.Enabled {
			hasWLAN := false
			for _, n := range cfg.Nodes {
				if _, ok := n.Interfaces["wlan"]; ok {
					hasWLAN = true
				}
			}
			if !hasWLAN {
				warns = append(warns, "uplink.optimizer: enabled but no node declares an interfaces.wlan Wi-Fi client interface — the optimizer has nothing to attach to")
			}
		}
	}
	return warns
}

// FindNode returns the node with the given id, or nil.
func (c *Config) FindNode(id string) *Node {
	for i := range c.Nodes {
		if c.Nodes[i].ID == id {
			return &c.Nodes[i]
		}
	}
	return nil
}
