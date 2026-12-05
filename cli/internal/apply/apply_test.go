package apply

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ngpfi/cli/internal/config"
	"ngpfi/cli/internal/render"
)

func loadExample(t *testing.T, name string) *config.Config {
	t.Helper()
	root, err := filepath.Abs("../../../")
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := config.Load(filepath.Join(root, "config", "examples", name))
	if err != nil {
		t.Fatalf("example %s failed to load: %v", name, err)
	}
	return cfg
}

// Destination map (ADR-007): spot-check every role's mapping.
func TestDestFor(t *testing.T) {
	cases := map[string]string{
		"gn-01/openwrt-uci/network":                   "etc/ngpfi/uci/network",
		"gn-01/openwrt-uci/wireless":                  "etc/ngpfi/uci/wireless",
		"gn-01/wpa_supplicant-wlan.conf":              "etc/ngpfi/wpa_supplicant-wlan.conf",
		"gn-01/uci-defaults/50-ngpfi":                 "etc/uci-defaults/50-ngpfi",
		"gn-01/opnsense/config.xml":                   "etc/ngpfi/opnsense/config.xml",
		"gn-01/nftables.rules":                        "etc/nftables.d/ngpfi.nft",
		"gn-01/split-dns.conf":                        "etc/dnsmasq.d/ngpfi-split-dns.conf",
		"gn-01/policy-routing.conf":                   "etc/ngpfi/policy-routing.conf",
		"gn-01/health-probe.service":                  "etc/systemd/system/ngpfi-health-probe.service",
		"gn-01/dtn-queue.service":                     "etc/systemd/system/ngpfi-dtn-queue.service",
		"gn-01/prometheus.yml":                        "etc/ngpfi/prometheus.yml",
		"en-01/hostapd.conf":                          "etc/hostapd/hostapd.conf",
		"en-01/dnsmasq.conf":                          "etc/ngpfi/virtualap/dnsmasq.conf",
		"en-01/split-dns.conf":                        "etc/dnsmasq.d/ngpfi-split-dns.conf",
		"en-01/nftables.rules":                        "etc/nftables.d/ngpfi-edge.nft",
		"en-01/docker-compose.yml":                    "var/lib/ngpfi/services/docker-compose.yml",
		"en-01/services/homedroid/docker-compose.yml": "var/lib/ngpfi/services/homedroid/docker-compose.yml",
		"en-01/services/termux/proot-profile.sh":      "var/lib/ngpfi/services/termux/proot-profile.sh",
		"en-01/virtualap.profile":                     "etc/ngpfi/virtualap.profile",
		"mbn-01/batman-adv.conf":                      "etc/ngpfi/mbn-01/batman-adv.conf",
		"cn-01/inventory.json":                        "etc/ngpfi/cn-01/inventory.json",
	}
	for rel, want := range cases {
		got, ok := DestFor(rel)
		if !ok {
			t.Errorf("DestFor(%q): no mapping", rel)
			continue
		}
		if filepath.ToSlash(got) != want {
			t.Errorf("DestFor(%q) = %q, want %q", rel, got, want)
		}
	}
	if _, ok := DestFor("no-separator"); ok {
		t.Error("DestFor without a node prefix must fail")
	}
}

// Build + Apply is idempotent: second run reports 0 changed, and the
// files on disk are the rendered bytes.
func TestBuildApplyIdempotent(t *testing.T) {
	cfg := loadExample(t, "full-five-node.yaml")
	root := t.TempDir()
	plan, renderDir, err := Build(cfg, root, render.TargetOpenWrt)
	if err != nil {
		t.Fatalf("Build failed: %v", err)
	}
	defer os.RemoveAll(renderDir)
	changed, unchanged := plan.Counts()
	if unchanged != 0 {
		t.Fatalf("first plan: %d unchanged, want 0 (empty root)", unchanged)
	}
	if changed == 0 {
		t.Fatal("first plan: 0 changed, want > 0")
	}
	if c, u, err := plan.Apply(renderDir); err != nil || c != changed || u != 0 {
		t.Fatalf("Apply = %d/%d, err %v; want %d/0, nil", c, u, err, changed)
	}
	nft, err := os.ReadFile(filepath.Join(root, "etc", "nftables.d", "ngpfi.nft"))
	if err != nil {
		t.Fatalf("gateway nftables ruleset not written: %v", err)
	}
	if !strings.Contains(string(nft), "policy drop") {
		t.Error("written nftables ruleset is not default-deny")
	}
	// Second build: everything unchanged; second apply: 0 changed.
	plan2, renderDir2, err := Build(cfg, root, render.TargetOpenWrt)
	if err != nil {
		t.Fatalf("second Build failed: %v", err)
	}
	defer os.RemoveAll(renderDir2)
	if c, u := plan2.Counts(); c != 0 || u != changed {
		t.Fatalf("second plan: %d changed, %d unchanged; want 0/%d", c, u, changed)
	}
	if c, u, err := plan2.Apply(renderDir2); err != nil || c != 0 {
		t.Fatalf("second Apply = %d/%d, err %v; want 0 changed", c, u, err)
	}
}

// Plan shows a real diff when a destination file was edited by hand.
func TestPlanDiffShowsChange(t *testing.T) {
	cfg := loadExample(t, "single-node.yaml")
	root := t.TempDir()
	plan, renderDir, err := Build(cfg, root, render.TargetOpenWrt)
	if err != nil {
		t.Fatalf("Build failed: %v", err)
	}
	defer os.RemoveAll(renderDir)
	if _, _, err := plan.Apply(renderDir); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	// Hand-edit one destination file.
	p := filepath.Join(root, "etc", "nftables.d", "ngpfi.nft")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("cannot read applied nftables ruleset: %v", err)
	}
	edited := strings.Replace(string(data), "policy drop", "policy accept", 1)
	if edited == string(data) {
		t.Fatal("test setup: could not edit the ruleset")
	}
	if err := os.WriteFile(p, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	plan2, renderDir2, err := Build(cfg, root, render.TargetOpenWrt)
	if err != nil {
		t.Fatalf("second Build failed: %v", err)
	}
	defer os.RemoveAll(renderDir2)
	var found *FilePlan
	for i := range plan2.Files {
		if plan2.Files[i].Dest == filepath.Join("etc", "nftables.d", "ngpfi.nft") {
			found = &plan2.Files[i]
		}
	}
	if found == nil {
		t.Fatal("plan has no entry for the edited ruleset")
	}
	if found.Status != StatusChanged {
		t.Fatalf("edited ruleset status = %s, want changed", found.Status)
	}
	if !strings.Contains(found.Diff, "-") || !strings.Contains(found.Diff, "policy accept") {
		t.Errorf("diff does not show the hand edit:\n%s", found.Diff)
	}
	if !strings.Contains(found.Diff, "+") || !strings.Contains(found.Diff, "policy drop") {
		t.Errorf("diff does not show the rendered content:\n%s", found.Diff)
	}
}

// Two gateways mapping to one root with different bytes is a hard error,
// not a silent flip (ADR-007).
func TestDestinationCollision(t *testing.T) {
	yaml := `version: 1
network:
  mesh_subnet: 10.20.0.0/16
  client_pool: 10.20.10.0/24
  service_subnet: 10.20.20.0/24
  mgmt_subnet: 10.20.99.0/24
  dns: {local_domain: mesh.local, upstream: [system]}
nodes:
  - id: gn-01
    role: gateway
    hardware: legacy-pc
    uplinks: [cellular]
    interfaces: {wan: eth0, lan: eth1, mesh: eth2, mgmt: eth3}
  - id: gn-02
    role: gateway
    hardware: legacy-pc
    uplinks: [cellular]
    interfaces: {wan: eth4, lan: eth5, mesh: eth6, mgmt: eth7}
uplink:
  failover: strict-priority
  probe_interval_s: 30
  down_threshold: 3
  up_threshold: 5
  dtn_on_p4: true
  providers:
    cellular: {adapter: mock, interface: wwan0}
security:
  reticulum: {enabled: true, identity_path: /var/lib/ngpfi/reticulum}
  firewall_default: deny
power: {mode: none}
`
	cfg, _, err := config.LoadBytes([]byte(yaml), "two-gateway.yaml")
	if err != nil {
		t.Fatalf("two-gateway config failed to load: %v", err)
	}
	if _, _, err := Build(cfg, t.TempDir(), render.TargetOpenWrt); err == nil {
		t.Fatal("Build with two gateways must fail with a destination collision")
	} else if !strings.Contains(err.Error(), "destination collision") {
		t.Fatalf("Build error = %v; want a destination collision error", err)
	}
}

// The unified diff is small, correct, and empty for identical content.
func TestDiffLines(t *testing.T) {
	d := diffLines("a\nb\nc\n", "a\nB\nc\n", "f.txt")
	if !strings.Contains(d, "-b\n") || !strings.Contains(d, "+B\n") {
		t.Errorf("changed-line diff wrong:\n%s", d)
	}
	if !strings.Contains(d, "@@ ") {
		t.Errorf("diff has no hunk header:\n%s", d)
	}
	d = diffLines("", "x\ny\n", "new.txt")
	if !strings.Contains(d, "+x\n") || !strings.Contains(d, "+y\n") {
		t.Errorf("new-file diff wrong:\n%s", d)
	}
	d = diffLines("same\n", "same\n", "same.txt")
	if strings.Contains(d, "-same") || strings.Contains(d, "+same") {
		t.Errorf("identical content must produce no +/- lines:\n%s", d)
	}
}
