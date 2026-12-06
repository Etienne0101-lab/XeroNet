// Package doctor runs real preflight checks (hardware, radios, power,
// permissions) on the local node. It reports facts it can observe and says
// plainly what it cannot check; it never claims a check passed that it
// could not run.
package doctor

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"
)

// Severity of a check result.
type Severity string

const (
	Pass Severity = "pass"
	Warn Severity = "warn"
	Fail Severity = "fail"
	Info Severity = "info"
)

// Check is one preflight result.
type Check struct {
	Name     string   `json:"name"`
	Severity Severity `json:"severity"`
	Detail   string   `json:"detail"`
}

// Report is the full doctor output.
type Report struct {
	Hostname string  `json:"hostname"`
	OS       string  `json:"os"`
	Arch     string  `json:"arch"`
	Checks   []Check `json:"checks"`
	// Summary counts.
	Passes   int `json:"passes"`
	Warnings int `json:"warnings"`
	Failures int `json:"failures"`
}

// Run executes all checks. identityPath is the Reticulum identity path to
// audit (empty = skip identity checks).
func Run(identityPath string) Report {
	host, _ := os.Hostname()
	rep := Report{Hostname: host, OS: runtime.GOOS, Arch: runtime.GOARCH}
	add := func(name string, sev Severity, format string, args ...interface{}) {
		rep.Checks = append(rep.Checks, Check{Name: name, Severity: sev, Detail: fmt.Sprintf(format, args...)})
		switch sev {
		case Pass:
			rep.Passes++
		case Warn:
			rep.Warnings++
		case Fail:
			rep.Failures++
		}
	}

	// --- Hardware ---
	if mem := memTotalKB(); mem > 0 {
		if mem < 512*1024 {
			add("hardware.memory", Fail, "only %d MB RAM; minimum is 512 MB", mem/1024)
		} else if mem < 2*1024*1024 {
			add("hardware.memory", Warn, "%d MB RAM; below the 2 GB gateway recommendation", mem/1024)
		} else {
			add("hardware.memory", Pass, "%d MB RAM", mem/1024)
		}
	} else {
		add("hardware.memory", Info, "could not read /proc/meminfo on this platform")
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs("/", &fs); err == nil {
		freeGB := float64(fs.Bavail*uint64(fs.Bsize)) / 1e9
		switch {
		case freeGB < 1:
			add("hardware.disk", Fail, "only %.1f GB free on /; minimum 1 GB", freeGB)
		case freeGB < 8:
			add("hardware.disk", Warn, "%.1f GB free on /; 8 GB recommended for a gateway", freeGB)
		default:
			add("hardware.disk", Pass, "%.1f GB free on /", freeGB)
		}
	} else {
		add("hardware.disk", Info, "could not stat /: %v", err)
	}
	if runtime.NumCPU() < 2 {
		add("hardware.cpu", Warn, "%d CPU; 2+ recommended", runtime.NumCPU())
	} else {
		add("hardware.cpu", Pass, "%d CPUs", runtime.NumCPU())
	}

	// --- Network interfaces ---
	ifaces, _ := filepath.Glob("/sys/class/net/*")
	var names []string
	for _, p := range ifaces {
		names = append(names, filepath.Base(p))
	}
	if len(names) == 0 {
		add("network.interfaces", Info, "no /sys/class/net entries readable on this platform")
	} else {
		nonLoop := 0
		for _, n := range names {
			if n != "lo" {
				nonLoop++
			}
		}
		if nonLoop == 0 {
			add("network.interfaces", Fail, "no non-loopback interface found (%v)", names)
		} else {
			add("network.interfaces", Pass, "%d interfaces: %s", len(names), strings.Join(names, ", "))
		}
	}

	// --- Radios (best effort; absence is a warning, not a failure, in Phase 0) ---
	wifi, _ := filepath.Glob("/sys/class/net/wlan*")
	lora, _ := filepath.Glob("/dev/ttyUSB*")
	if len(wifi) == 0 && len(lora) == 0 {
		add("radios.present", Warn, "no Wi-Fi (wlan*) or LoRa USB (/dev/ttyUSB*) device detected; mesh/edge roles need radios")
	} else {
		add("radios.present", Pass, "wifi=%d lora-usb=%d", len(wifi), len(lora))
	}

	// --- Power ---
	if _, err := os.Stat("/sys/class/power_supply"); err == nil {
		entries, _ := os.ReadDir("/sys/class/power_supply")
		var kinds []string
		for _, e := range entries {
			kinds = append(kinds, e.Name())
		}
		if len(kinds) == 0 {
			add("power.supply", Info, "power supply directory present but empty (no battery/AC entries on this host)")
		} else {
			add("power.supply", Pass, "power supplies: %s", strings.Join(kinds, ", "))
		}
	} else {
		add("power.supply", Info, "no /sys/class/power_supply (not a battery host or not Linux)")
	}
	if _, err := os.Stat("/data/data/mattecarra.accapp"); err == nil {
		add("power.acca", Pass, "ACCA installed (battery charge control available)")
	} else {
		add("power.acca", Info, "ACCA not detected; use bypass charging or a smart plug (see docs/hardware-bom.md)")
	}

	// --- Permissions / identity ---
	if os.Geteuid() == 0 {
		add("perms.root", Pass, "running as root (required for apply/install)")
	} else {
		add("perms.root", Warn, "not running as root; apply/install will need sudo")
	}
	if identityPath != "" {
		if st, err := os.Stat(identityPath); err == nil {
			if st.Mode().Perm()&0o077 != 0 {
				add("security.identity-perms", Fail, "identity at %s is world/group readable (%o); must be 0600", identityPath, st.Mode().Perm())
			} else {
				add("security.identity-perms", Pass, "identity at %s has safe permissions (%o)", identityPath, st.Mode().Perm())
			}
		} else if os.IsNotExist(err) {
			add("security.identity-perms", Info, "no identity yet at %s (generated on first boot)", identityPath)
		} else {
			add("security.identity-perms", Warn, "cannot stat identity at %s: %v", identityPath, err)
		}
	}

	// --- Listening ports (from /proc/net/tcp*) ---
	ports := listeningPorts()
	if len(ports) == 0 {
		add("security.listening-ports", Info, "no listening TCP ports found in /proc/net/tcp* (or not Linux)")
	} else {
		bad := []int{}
		for _, p := range ports {
			if p == 23 {
				bad = append(bad, p) // telnet must never listen
			}
		}
		if len(bad) > 0 {
			add("security.listening-ports", Fail, "insecure service listening on port(s): %v", bad)
		} else {
			add("security.listening-ports", Pass, "listening TCP ports: %v", ports)
		}
	}

	// --- Firewall tooling ---
	for _, tool := range []string{"/usr/sbin/nft", "/usr/sbin/iptables", "/sbin/nft"} {
		if _, err := os.Stat(tool); err == nil {
			add("security.firewall", Pass, "firewall tooling present: %s", tool)
			goto firewallDone
		}
	}
	add("security.firewall", Warn, "no nft/iptables binary found; default-deny firewall cannot be verified on this host")
firewallDone:

	// --- Phase 1: split DNS + installed rulesets + service-plane runtime ---
	if _, err := os.Stat("/etc/dnsmasq.d/ngpfi-split-dns.conf"); err == nil {
		add("dns.split", Pass, "split DNS drop-in installed (/etc/dnsmasq.d/ngpfi-split-dns.conf)")
	} else {
		add("dns.split", Info, "split DNS not installed on this host (install with install-gateway.sh / install-edge.sh)")
	}
	if _, err := os.Stat("/etc/nftables.d/ngpfi.nft"); err == nil {
		add("firewall.ruleset", Pass, "gateway nftables ruleset installed (/etc/nftables.d/ngpfi.nft)")
	} else if _, err := os.Stat("/etc/nftables.d/ngpfi-edge.nft"); err == nil {
		add("firewall.ruleset", Pass, "edge nftables ruleset installed (/etc/nftables.d/ngpfi-edge.nft)")
	} else {
		add("firewall.ruleset", Info, "no NGP-FI nftables ruleset installed on this host")
	}
	if _, err := os.Stat("/usr/bin/docker"); err == nil {
		add("services.docker", Pass, "docker present (Homedroid/Podroid runtime)")
	} else {
		add("services.docker", Info, "docker not present; Homedroid/Podroid containers need it on the edge node")
	}

	// --- Default credentials (checkable surface in Phase 0) ---
	if found := scanDefaultPasswords(); found != "" {
		add("security.default-credentials", Fail, "default credential marker found: %s", found)
	} else {
		add("security.default-credentials", Pass, "no default-credential markers found in NGP-FI state/config")
	}
	return rep
}

// AddCheck appends one check and updates the summary counts.
func (r *Report) AddCheck(c Check) {
	r.Checks = append(r.Checks, c)
	switch c.Severity {
	case Pass:
		r.Passes++
	case Warn:
		r.Warnings++
	case Fail:
		r.Failures++
	}
}

// knownMetrics is the §4 metric allow-list (ADR-027): every metric
// name an alert-rule expression may reference, plus Prometheus's own
// `up`. The frozen dtn_* names are kept unprefixed —
// ngpfi_dtn_queue_depth never existed and must be caught here.
var knownMetrics = map[string]bool{
	"up": true,
	"ngpfi_uplink_healthy": true, "ngpfi_uplink_active": true,
	"ngpfi_uplink_latency_ms": true, "ngpfi_uplink_transitions_total": true,
	"ngpfi_p1_source_info": true,
	"ngpfi_optimizer_score": true, "ngpfi_optimizer_selected": true,
	"ngpfi_optimizer_candidates": true, "ngpfi_optimizer_enabled": true,
	"ngpfi_mesh_peers": true, "ngpfi_mesh_peer_tq": true,
	"ngpfi_deadmesh_active": true, "ngpfi_ha_master": true,
	"ngpfi_alerts_firing": true,
	"dtn_queue_depth": true, "dtn_oldest_bundle_age_seconds": true,
	"dtn_bundles_enqueued_total": true, "dtn_bundles_flushed_total": true,
}

// RunControllerChecks runs the Phase 5 controller checks (brief §1
// task 8). stateDir is the daemon state dir; configNodeCount is the
// node count of the loaded deployment config (hasConfig false when
// no config was found). Every check is Info when its files are
// absent — never Fail on a node that is not a controller. The API
// check warns, never fails, when the daemon is down.
func RunControllerChecks(stateDir string, configNodeCount int, hasConfig bool) []Check {
	var out []Check
	add := func(name string, sev Severity, format string, args ...interface{}) {
		out = append(out, Check{Name: name, Severity: sev, Detail: fmt.Sprintf(format, args...)})
	}

	// --- inventory.json ---
	invPath := filepath.Join(stateDir, "inventory", "inventory.json")
	if data, err := os.ReadFile(invPath); err != nil {
		add("controller.inventory", Info, "no inventory installed at %s (run install-controller.sh --config <file>)", invPath)
	} else {
		var inv struct {
			Nodes []struct {
				ID string `json:"id"`
			} `json:"nodes"`
		}
		if err := json.Unmarshal(data, &inv); err != nil {
			add("controller.inventory", Fail, "inventory.json does not parse: %v", err)
		} else if hasConfig && len(inv.Nodes) != configNodeCount {
			add("controller.inventory", Fail, "inventory has %d node(s), config has %d", len(inv.Nodes), configNodeCount)
		} else {
			add("controller.inventory", Pass, "inventory.json parses, %d node(s)", len(inv.Nodes))
		}
	}

	// --- dashboards ---
	dashDir := filepath.Join(stateDir, "dashboards")
	entries, err := os.ReadDir(dashDir)
	if err != nil {
		add("controller.dashboards", Info, "no dashboards installed at %s (run install-controller.sh --config <file>)", dashDir)
	} else {
		var names []string
		bad := ""
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			names = append(names, e.Name())
			data, err := os.ReadFile(filepath.Join(dashDir, e.Name()))
			if err != nil {
				bad = fmt.Sprintf("cannot read %s: %v", e.Name(), err)
				break
			}
			var doc struct {
				UID string `json:"uid"`
			}
			if err := json.Unmarshal(data, &doc); err != nil {
				bad = fmt.Sprintf("%s does not parse as JSON: %v", e.Name(), err)
				break
			}
			if doc.UID == "" {
				bad = fmt.Sprintf("%s has no uid (not importable)", e.Name())
				break
			}
		}
		if bad != "" {
			add("controller.dashboards", Fail, "%s", bad)
		} else if len(names) == 0 {
			add("controller.dashboards", Info, "dashboards directory %s is empty", dashDir)
		} else {
			add("controller.dashboards", Pass, "%d dashboard(s) parse: %s", len(names), strings.Join(names, ", "))
		}
	}

	// --- alert rules ---
	rulesPath := "/etc/prometheus/rules.d/ngpfi.yml"
	if data, err := os.ReadFile(rulesPath); err != nil {
		add("controller.alert-rules", Info, "no alert rules installed at %s (run install-controller.sh --config <file>)", rulesPath)
	} else {
		var doc struct {
			Groups []struct {
				Rules []struct {
					Alert string `yaml:"alert"`
					Expr  string `yaml:"expr"`
					For   string `yaml:"for"`
				} `yaml:"rules"`
			} `yaml:"groups"`
		}
		if err := yaml.Unmarshal(data, &doc); err != nil {
			add("controller.alert-rules", Fail, "alert-rules.yml does not parse as YAML: %v", err)
		} else {
			n := 0
			var bad []string
			for _, g := range doc.Groups {
				for _, r := range g.Rules {
					n++
					if r.Alert == "" || r.Expr == "" {
						bad = append(bad, "rule without alert/expr")
						continue
					}
					for _, tok := range metricTokens(r.Expr) {
						if !knownMetrics[tok] {
							bad = append(bad, fmt.Sprintf("rule %s references unknown metric %s", r.Alert, tok))
						}
					}
				}
			}
			switch {
			case n == 0:
				add("controller.alert-rules", Fail, "alert-rules.yml parses but contains no rules")
			case len(bad) > 0:
				add("controller.alert-rules", Fail, "%s", strings.Join(bad, "; "))
			default:
				add("controller.alert-rules", Pass, "%d rule(s), every expr references known metrics", n)
			}
		}
	}

	// --- API reachability (metrics-addr) ---
	addrPath := filepath.Join(stateDir, "metrics-addr")
	addrData, err := os.ReadFile(addrPath)
	if err != nil {
		add("controller.api", Info, "no metrics-addr file (daemon not running or HTTP disabled)")
	} else {
		addr := strings.TrimSpace(string(addrData))
		client := &http.Client{Timeout: 2 * time.Second}
		resp, err := client.Get("http://" + addr + "/api/v1/health")
		if err != nil {
			add("controller.api", Warn, "GET /api/v1/health on %s failed: %v (daemon may be down)", addr, err)
		} else {
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				add("controller.api", Warn, "GET /api/v1/health on %s returned HTTP %d", addr, resp.StatusCode)
			} else {
				add("controller.api", Pass, "GET /api/v1/health on %s returned 200", addr)
			}
		}
	}

	// --- API token auth (Phase 6, ADR-031) ---
	// The daemon writes <state-dir>/api-auth ("token" or "none" —
	// never the token value). A non-loopback bind without a token is
	// a Warn: the MGMT-VLAN nftables rule is the only protection
	// then, and an operator should set NGPFI_API_TOKEN. Loopback-only
	// binds do not need a token.
	if err == nil {
		addr := strings.TrimSpace(string(addrData))
		host, _, _ := strings.Cut(addr, ":")
		loopback := host == "127.0.0.1" || host == "::1" || host == "localhost"
		authData, aerr := os.ReadFile(filepath.Join(stateDir, "api-auth"))
		if aerr != nil {
			add("security.api-auth", Info, "no api-auth marker (daemon predates Phase 6 — restart it to record token state)")
		} else if loopback {
			add("security.api-auth", Pass, "API bound to loopback %s (token optional)", addr)
		} else if strings.TrimSpace(string(authData)) == "token" {
			add("security.api-auth", Pass, "API bound to %s with token auth enabled", addr)
		} else {
			add("security.api-auth", Warn, "API bound to %s WITHOUT a token — set NGPFI_API_TOKEN on the daemon (or bind loopback-only)", addr)
		}
	} else {
		add("security.api-auth", Info, "no metrics-addr file (daemon not running — API auth not checkable)")
	}

	// --- keepalived (HA) ---
	kaPath := "/etc/keepalived/keepalived.conf"
	if _, err := os.Stat(kaPath); err != nil {
		add("controller.ha", Info, "no keepalived.conf installed (single-gateway deployment, or install with ngpfi apply)")
	} else if keepalived, err := exec.LookPath("keepalived"); err == nil {
		cmd := exec.Command(keepalived, "-t", "-f", kaPath)
		if out, err := cmd.CombinedOutput(); err != nil {
			add("controller.ha", Fail, "keepalived -t failed for %s: %v (%s)", kaPath, err, strings.TrimSpace(string(out)))
		} else {
			add("controller.ha", Pass, "keepalived -t passed for %s", kaPath)
		}
	} else {
		// Structural check: the VRRP block must be present and no
		// auth directives (ADR-016).
		data, _ := os.ReadFile(kaPath)
		body := string(data)
		missing := []string{}
		for _, want := range []string{"vrrp_instance", "virtual_router_id", "virtual_ipaddress"} {
			if !strings.Contains(body, want) {
				missing = append(missing, want)
			}
		}
		badAuth := false
		for _, line := range strings.Split(body, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "auth_pass") || strings.HasPrefix(trimmed, "auth_type") {
				badAuth = true
			}
		}
		switch {
		case len(missing) > 0:
			add("controller.ha", Fail, "keepalived.conf is missing %s (keepalived binary absent — structural check only)", strings.Join(missing, ", "))
		case badAuth:
			add("controller.ha", Fail, "keepalived.conf contains an auth directive (ADR-016)")
		default:
			add("controller.ha", Pass, "keepalived.conf is structurally valid (keepalived binary absent — structural check only)")
		}
	}
	return out
}

// metricTokens extracts the metric-like identifiers from a PromQL
// expression: ngpfi_* / dtn_* / up tokens. Label selectors {...},
// grouping clauses (on/ignoring/by/without/group_left/group_right),
// and function names are not metrics — their contents are label
// names, not metric names.
func metricTokens(expr string) []string {
	// Strip grouping clauses (on(...), by(...), without(...),
	// ignoring(...), group_left/right(...)) — their contents are
	// label names. Balanced-paren scan, keyword by keyword.
	for _, kw := range []string{"on(", "ignoring(", "by(", "without(", "group_left(", "group_right("} {
		for {
			i := strings.Index(expr, kw)
			if i < 0 {
				break
			}
			depth := 0
			j := i + len(kw) - 1 // at the '('
			for ; j < len(expr); j++ {
				if expr[j] == '(' {
					depth++
				} else if expr[j] == ')' {
					depth--
					if depth == 0 {
						break
					}
				}
			}
			if j >= len(expr) {
				break
			}
			expr = expr[:i] + " " + expr[j+1:]
		}
	}
	// Strip label selectors {…} — their contents are label
	// names/values, not metrics.
	for {
		start := strings.Index(expr, "{")
		if start < 0 {
			break
		}
		end := strings.Index(expr[start:], "}")
		if end < 0 {
			break
		}
		expr = expr[:start] + " " + expr[start+end+1:]
	}
	keywords := map[string]bool{
		"and": true, "or": true, "unless": true,
		"sum": true, "rate": true, "changes": true, "increase": true,
		"avg": true, "min": true, "max": true, "count": true,
	}
	var out []string
	for _, tok := range strings.FieldsFunc(expr, func(r rune) bool {
		return !(r == '_' || r == ':' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'))
	}) {
		if tok == "" || keywords[tok] {
			continue
		}
		// Skip numbers and durations (5m, 90s, 1h).
		if tok[0] >= '0' && tok[0] <= '9' {
			continue
		}
		out = append(out, tok)
	}
	return out
}

// ExitCode maps a report to the §6.1 exit codes: 0 clean, 3 any failure,
// 4 warnings only.
func (r Report) ExitCode() int {
	if r.Failures > 0 {
		return 3
	}
	if r.Warnings > 0 {
		return 4
	}
	return 0
}

func memTotalKB() int64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "MemTotal:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				v, _ := strconv.ParseInt(fields[1], 10, 64)
				return v
			}
		}
	}
	return 0
}

// listeningPorts parses /proc/net/tcp and tcp6 for LISTEN sockets (state 0A).
func listeningPorts() []int {
	var ports []int
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n")[1:] {
			fields := strings.Fields(line)
			if len(fields) < 4 || fields[3] != "0A" {
				continue
			}
			parts := strings.Split(fields[1], ":")
			if len(parts) != 2 {
				continue
			}
			p, err := strconv.ParseInt(parts[1], 16, 32)
			if err == nil {
				ports = append(ports, int(p))
			}
		}
	}
	return ports
}

// scanDefaultPasswords looks for known default-credential markers in the
// NGP-FI state directory. Phase 0 surface is small by design; the check
// grows with the service plane in Phase 1.
func scanDefaultPasswords() string {
	home, _ := os.UserHomeDir()
	for _, p := range []string{
		filepath.Join(home, ".local", "state", "ngpfi"),
		"/etc/ngpfi",
		"/var/lib/ngpfi",
	} {
		entries, err := os.ReadDir(p)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			data, err := os.ReadFile(filepath.Join(p, e.Name()))
			if err != nil {
				continue
			}
			lower := strings.ToLower(string(data))
			for _, marker := range []string{"password: admin", "password: password", "password: changeme", "admin:admin"} {
				if strings.Contains(lower, marker) {
					return p + "/" + e.Name() + " contains " + marker
				}
			}
		}
	}
	return ""
}
