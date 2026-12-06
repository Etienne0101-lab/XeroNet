// Package apply maps rendered artifacts to their real destinations on a
// node and writes them idempotently (Phase 1, ADR-007).
//
// Destination layout (root = "/" on a real node, or a sandbox dir under
// --root for testing):
//
//	gateway  openwrt-uci/network        -> etc/ngpfi/uci/network
//	         openwrt-uci/wireless       -> etc/ngpfi/uci/wireless
//	         wpa_supplicant-wlan.conf   -> etc/ngpfi/wpa_supplicant-wlan.conf
//	         uci-defaults/50-ngpfi      -> etc/uci-defaults/50-ngpfi
//	         opnsense/config.xml        -> etc/ngpfi/opnsense/config.xml
//	         openwrt-image/README       -> etc/ngpfi/openwrt-image/README
//	         nftables.rules             -> etc/nftables.d/ngpfi.nft
//	         split-dns.conf             -> etc/dnsmasq.d/ngpfi-split-dns.conf
//	         policy-routing.conf        -> etc/ngpfi/policy-routing.conf
//	         *.service                  -> etc/systemd/system/ngpfi-<name>
//	         prometheus.yml             -> etc/ngpfi/prometheus.yml
//	         jurisdiction-note.txt      -> etc/ngpfi/jurisdiction-note.txt
//	edge     hostapd.conf               -> etc/hostapd/hostapd.conf
//	         dnsmasq.conf               -> etc/ngpfi/virtualap/dnsmasq.conf
//	         split-dns.conf             -> etc/dnsmasq.d/ngpfi-split-dns.conf
//	         nftables.rules             -> etc/nftables.d/ngpfi-edge.nft
//	         docker-compose.yml         -> var/lib/ngpfi/services/docker-compose.yml
//	         services/<svc>/...         -> var/lib/ngpfi/services/<svc>/...
//	         virtualap.profile          -> etc/ngpfi/virtualap.profile
//	mbn/cn   <artifact>                 -> etc/ngpfi/<node-id>/<artifact>
//
// Plan shows what would change (with a unified diff for changed text
// files) without writing; DryRun is Plan with no writes; Apply writes
// only changed files and reports changed/unchanged counts.
package apply

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"ngpfi/cli/internal/config"
	"ngpfi/cli/internal/render"
)

// Status of one file in a plan.
type Status string

const (
	StatusNew       Status = "new"
	StatusChanged   Status = "changed"
	StatusUnchanged Status = "unchanged"
)

// FilePlan is one artifact -> destination mapping with its diff.
type FilePlan struct {
	Node      string `json:"node"`
	Artifact  string `json:"artifact"`
	Dest      string `json:"destination"` // path under root, slash-separated
	Status    Status `json:"status"`
	Diff      string `json:"diff,omitempty"` // unified diff, changed files only
	OldExists bool   `json:"old_exists"`
}

// Plan is the full preview of an apply run.
type Plan struct {
	Root  string     `json:"root"`
	Files []FilePlan `json:"files"`
}

// DestFor maps a rendered artifact (as emitted by render, e.g.
// "gn-01/nftables.rules") to its destination path under root. The second
// return is false when the artifact has no real destination (should not
// happen for artifacts render emits).
func DestFor(rel string) (string, bool) {
	parts := strings.SplitN(rel, string(filepath.Separator), 2)
	if len(parts) != 2 {
		return "", false
	}
	node, artifact := parts[0], parts[1]
	switch {
	case strings.HasPrefix(node, "gn-"):
		return gatewayDest(artifact), true
	case strings.HasPrefix(node, "en-"):
		return edgeDest(artifact), true
	default: // mbn-*, cn-*: keep node-scoped layout under /etc/ngpfi
		return filepath.Join("etc", "ngpfi", node, artifact), true
	}
}

func gatewayDest(artifact string) string {
	switch artifact {
	case "openwrt-uci/network":
		return filepath.Join("etc", "ngpfi", "uci", "network")
	case "openwrt-uci/wireless":
		return filepath.Join("etc", "ngpfi", "uci", "wireless")
	case "wpa_supplicant-wlan.conf":
		return filepath.Join("etc", "ngpfi", "wpa_supplicant-wlan.conf")
	case "uci-defaults/50-ngpfi":
		return filepath.Join("etc", "uci-defaults", "50-ngpfi")
	case "opnsense/config.xml":
		return filepath.Join("etc", "ngpfi", "opnsense", "config.xml")
	case "openwrt-image/README":
		return filepath.Join("etc", "ngpfi", "openwrt-image", "README")
	case "nftables.rules":
		return filepath.Join("etc", "nftables.d", "ngpfi.nft")
	case "split-dns.conf":
		return filepath.Join("etc", "dnsmasq.d", "ngpfi-split-dns.conf")
	case "policy-routing.conf":
		return filepath.Join("etc", "ngpfi", "policy-routing.conf")
	case "prometheus.yml":
		return filepath.Join("etc", "ngpfi", "prometheus.yml")
	case "keepalived.conf":
		// keepalived reads /etc/keepalived/keepalived.conf by
		// default; the rendered unit passes -f with the same path
		// (Phase 5, ADR-025). It must NOT land under /etc/ngpfi.
		return filepath.Join("etc", "keepalived", "keepalived.conf")
	case "jurisdiction-note.txt":
		return filepath.Join("etc", "ngpfi", "jurisdiction-note.txt")
	default:
		if strings.HasSuffix(artifact, ".service") {
			// Installed unit names carry the ngpfi- prefix (avoids
			// collisions with other packages' units).
			return filepath.Join("etc", "systemd", "system", "ngpfi-"+filepath.Base(artifact))
		}
		return filepath.Join("etc", "ngpfi", artifact)
	}
}

func edgeDest(artifact string) string {
	switch artifact {
	case "hostapd.conf":
		return filepath.Join("etc", "hostapd", "hostapd.conf")
	case "dnsmasq.conf":
		return filepath.Join("etc", "ngpfi", "virtualap", "dnsmasq.conf")
	case "split-dns.conf":
		return filepath.Join("etc", "dnsmasq.d", "ngpfi-split-dns.conf")
	case "nftables.rules":
		return filepath.Join("etc", "nftables.d", "ngpfi-edge.nft")
	case "docker-compose.yml":
		return filepath.Join("var", "lib", "ngpfi", "services", "docker-compose.yml")
	case "virtualap.profile":
		return filepath.Join("etc", "ngpfi", "virtualap.profile")
	default:
		if strings.HasPrefix(artifact, "services/") {
			return filepath.Join("var", "lib", "ngpfi", artifact)
		}
		return filepath.Join("etc", "ngpfi", artifact)
	}
}

// Build renders cfg (to a temp dir) and compares every artifact with its
// destination under root, returning the plan. It writes nothing.
func Build(cfg *config.Config, root string, target render.RenderTarget) (*Plan, string, error) {
	tmp, err := os.MkdirTemp("", "ngpfi-render-*")
	if err != nil {
		return nil, "", err
	}
	written, err := render.RenderWithTarget(cfg, tmp, target)
	if err != nil {
		os.RemoveAll(tmp)
		return nil, "", err
	}
	plan := &Plan{Root: root}
	// seen tracks destination -> (artifact, content). Two artifacts may
	// share a destination only when their bytes are identical (e.g. the
	// deployment-wide split-dns.conf); different bytes mapping to one
	// destination is a hard error, not a silent flip — apply --root
	// supports one gateway and one edge node per root (ADR-007).
	seen := map[string]string{}
	seenRel := map[string]string{}
	for _, rel := range written {
		node := strings.SplitN(rel, string(filepath.Separator), 2)[0]
		dest, ok := DestFor(rel)
		if !ok {
			os.RemoveAll(tmp)
			return nil, "", fmt.Errorf("no destination mapping for artifact %q", rel)
		}
		src := filepath.Join(tmp, rel)
		data, err := os.ReadFile(src)
		if err != nil {
			os.RemoveAll(tmp)
			return nil, "", err
		}
		if prev, dup := seen[dest]; dup {
			if prev != string(data) {
				os.RemoveAll(tmp)
				return nil, "", fmt.Errorf("destination collision: %q and %q both map to %q with different content (apply --root supports one gateway and one edge node per root)", seenRel[dest], rel, dest)
			}
			continue // identical bytes, one destination: write once
		}
		seen[dest] = string(data)
		seenRel[dest] = rel
		fp := FilePlan{Node: node, Artifact: rel, Dest: dest}
		old, err := os.ReadFile(filepath.Join(root, dest))
		if err != nil {
			if !os.IsNotExist(err) {
				os.RemoveAll(tmp)
				return nil, "", err
			}
			fp.Status = StatusNew
			fp.Diff = diffLines("", string(data), dest)
		} else {
			fp.OldExists = true
			if string(old) == string(data) {
				fp.Status = StatusUnchanged
			} else {
				fp.Status = StatusChanged
				fp.Diff = diffLines(string(old), string(data), dest)
			}
		}
		plan.Files = append(plan.Files, fp)
	}
	sort.Slice(plan.Files, func(i, j int) bool { return plan.Files[i].Dest < plan.Files[j].Dest })
	return plan, tmp, nil
}

// Counts returns (changed, unchanged) over the plan (new counts as changed).
func (p *Plan) Counts() (changed, unchanged int) {
	for _, f := range p.Files {
		if f.Status == StatusUnchanged {
			unchanged++
		} else {
			changed++
		}
	}
	return changed, unchanged
}

// Apply executes the plan: writes every new/changed file under root,
// creating parent dirs as needed. Unchanged files are left untouched.
// It returns changed/unchanged counts.
func (p *Plan) Apply(renderDir string) (changed, unchanged int, err error) {
	for _, f := range p.Files {
		if f.Status == StatusUnchanged {
			unchanged++
			continue
		}
		src := filepath.Join(renderDir, f.Artifact)
		data, err := os.ReadFile(src)
		if err != nil {
			return changed, unchanged, err
		}
		dst := filepath.Join(p.Root, f.Dest)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return changed, unchanged, err
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return changed, unchanged, err
		}
		changed++
	}
	return changed, unchanged, nil
}

// diffOp is one line of a line-diff.
type diffOp struct {
	kind byte // ' ', '-', '+'
	line string
}

// diffLines produces a small unified diff (---/+++/@@ hunks with -/+
// lines) between old and new text. Line-based LCS; files here are small.
func diffLines(old, new, path string) string {
	a := splitLines(old)
	b := splitLines(new)
	// LCS table.
	n, m := len(a), len(b)
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	var ops []diffOp
	for i, j := 0, 0; i < n || j < m; {
		switch {
		case i < n && j < m && a[i] == b[j]:
			ops = append(ops, diffOp{' ', a[i]})
			i++
			j++
		case j < m && (i == n || dp[i][j+1] >= dp[i+1][j]):
			ops = append(ops, diffOp{'+', b[j]})
			j++
		default:
			ops = append(ops, diffOp{'-', a[i]})
			i++
		}
	}
	const ctx = 3
	var sb strings.Builder
	fmt.Fprintf(&sb, "--- a/%s\n+++ b/%s\n", path, path)
	// Group change runs into hunks: changes separated by <= 2*ctx context
	// lines merge into one hunk.
	i := 0
	for i < len(ops) {
		if ops[i].kind == ' ' {
			i++
			continue
		}
		first := i
		last := i
		for j := i + 1; j < len(ops); j++ {
			if ops[j].kind != ' ' {
				last = j
				continue
			}
			gap := 0
			for k := j; k < len(ops) && ops[k].kind == ' '; k++ {
				gap++
			}
			if gap > 2*ctx {
				break
			}
			for k := j; k < len(ops) && ops[k].kind == ' '; k++ {
				j = k
			}
		}
		start := first - ctx
		if start < 0 {
			start = 0
		}
		end := last + 1 + ctx
		if end > len(ops) {
			end = len(ops)
		}
		oldStart, newStart := 1, 1
		for k := 0; k < start; k++ {
			if ops[k].kind != '+' {
				oldStart++
			}
			if ops[k].kind != '-' {
				newStart++
			}
		}
		oldCount, newCount := 0, 0
		for k := start; k < end; k++ {
			if ops[k].kind != '+' {
				oldCount++
			}
			if ops[k].kind != '-' {
				newCount++
			}
		}
		fmt.Fprintf(&sb, "@@ -%d,%d +%d,%d @@\n", oldStart, oldCount, newStart, newCount)
		for k := start; k < end; k++ {
			fmt.Fprintf(&sb, "%c%s\n", ops[k].kind, ops[k].line)
		}
		i = end
	}
	return sb.String()
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}
