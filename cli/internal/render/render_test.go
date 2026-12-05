package render

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ngpfi/cli/internal/config"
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

func renderAll(t *testing.T, cfg *config.Config, dir string) map[string][]byte {
	t.Helper()
	if _, err := Render(cfg, dir); err != nil {
		t.Fatalf("render failed: %v", err)
	}
	out := map[string][]byte{}
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[rel] = data
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Determinism (§6.4): identical input -> byte-identical output, twice.
func TestRenderDeterministic(t *testing.T) {
	cfg := loadExample(t, "full-five-node.yaml")
	a := renderAll(t, cfg, t.TempDir())
	b := renderAll(t, cfg, t.TempDir())
	if len(a) != len(b) {
		t.Fatalf("render produced %d files then %d files", len(a), len(b))
	}
	for rel, dataA := range a {
		dataB, ok := b[rel]
		if !ok {
			t.Fatalf("second render missing file %s", rel)
		}
		if !bytes.Equal(dataA, dataB) {
			t.Fatalf("file %s differs between renders", rel)
		}
	}
}

// Re-render into the same directory is a no-op (idempotency).
func TestRenderIdempotent(t *testing.T) {
	cfg := loadExample(t, "single-node.yaml")
	dir := t.TempDir()
	first := renderAll(t, cfg, dir)
	second := renderAll(t, cfg, dir)
	for rel, data := range first {
		if !bytes.Equal(data, second[rel]) {
			t.Fatalf("re-render changed %s", rel)
		}
	}
}

// Every role emits its §6.4 artifact set.
func TestArtifactsPerRole(t *testing.T) {
	cfg := loadExample(t, "full-five-node.yaml")
	files := renderAll(t, cfg, t.TempDir())
	want := map[string][]string{
		"gn-01":  {"openwrt-uci/network", "nftables.rules", "policy-routing.conf", "health-probe.service", "dtn-queue.service", "deadmesh.service", "prometheus.yml"},
		"en-01":  {"hostapd.conf", "dnsmasq.conf", "nftables.rules", "virtualap.profile", "docker-compose.yml", "split-dns.conf"},
		"mbn-01": {"batman-adv.conf", "halow.conf", "meshtastic-channel.yaml", "reticulum.conf", "gate-advertisement.conf"},
		"cn-01":  {"inventory.json", "playbook.yml", "grafana-dashboard.json", "alert-rules.yml"},
	}
	for node, names := range want {
		for _, name := range names {
			if _, ok := files[filepath.Join(node, name)]; !ok {
				t.Errorf("node %s missing artifact %s", node, name)
			}
		}
	}
}

// Split DNS (§6.5): the edge dnsmasq config routes *.mesh.local locally.
func TestSplitDNS(t *testing.T) {
	cfg := loadExample(t, "single-node.yaml")
	files := renderAll(t, cfg, t.TempDir())
	dnsmasq := string(files[filepath.Join("en-01", "dnsmasq.conf")])
	if !strings.Contains(dnsmasq, "mesh.local") {
		t.Error("edge dnsmasq.conf does not route mesh.local to the service plane")
	}
}

// Security (§7.3): no rendered artifact contains a real credential value.
// Secrets are referenced by path only.
func TestNoSecretsInArtifacts(t *testing.T) {
	cfg := loadExample(t, "full-five-node.yaml")
	files := renderAll(t, cfg, t.TempDir())
	for rel, data := range files {
		for _, line := range strings.Split(string(data), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "wpa_passphrase=") && !strings.Contains(trimmed, "<see") {
				t.Errorf("%s renders a WPA passphrase value: %q", rel, line)
			}
			if strings.HasPrefix(trimmed, "psk:") && !strings.Contains(trimmed, "<see") {
				t.Errorf("%s renders a PSK value: %q", rel, line)
			}
		}
		if strings.Contains(string(data), "password: admin") || strings.Contains(string(data), "password: password") {
			t.Errorf("%s contains a default password", rel)
		}
	}
}

// Gateway firewall posture (§7.3): default-deny inbound.
func TestGatewayFirewallDefaultDeny(t *testing.T) {
	cfg := loadExample(t, "single-node.yaml")
	files := renderAll(t, cfg, t.TempDir())
	nft := string(files[filepath.Join("gn-01", "nftables.rules")])
	if !strings.Contains(nft, "policy drop") {
		t.Error("gateway nftables ruleset is not default-deny")
	}
}
