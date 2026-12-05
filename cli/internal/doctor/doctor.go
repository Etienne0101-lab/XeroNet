// Package doctor runs real preflight checks (hardware, radios, power,
// permissions) on the local node. It reports facts it can observe and says
// plainly what it cannot check; it never claims a check passed that it
// could not run.
package doctor

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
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
