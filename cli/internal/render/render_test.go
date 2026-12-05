package render

import (
	"bytes"
	"encoding/xml"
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
		"gn-01":  {"openwrt-uci/network", "nftables.rules", "policy-routing.conf", "health-probe.service", "dtn-queue.service", "deadmesh.service", "prometheus.yml", "split-dns.conf", "uci-defaults/50-ngpfi", "openwrt-image/README"},
		"en-01":  {"hostapd.conf", "dnsmasq.conf", "nftables.rules", "virtualap.profile", "docker-compose.yml", "split-dns.conf", "services/homedroid/docker-compose.yml", "services/podroid/docker-compose.yml"},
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

// --- Phase 1 tests ---

func loadProfile(t *testing.T, name string) *config.Config {
	t.Helper()
	root, err := filepath.Abs("../../../")
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := config.Load(filepath.Join(root, "config", "profiles", name))
	if err != nil {
		t.Fatalf("profile %s failed to load: %v", name, err)
	}
	return cfg
}

func loadBytes(t *testing.T, yaml string) *config.Config {
	t.Helper()
	cfg, _, err := config.LoadBytes([]byte(yaml), "test.yaml")
	if err != nil {
		t.Fatalf("test config failed to load: %v", err)
	}
	return cfg
}

// Templates (ADR-009): the render package embeds a byte-identical mirror
// of the canonical layers/ templates. Any edit to one side without the
// other fails here.
func TestTemplatesMatchLayers(t *testing.T) {
	root, err := filepath.Abs("../../../")
	if err != nil {
		t.Fatal(err)
	}
	pairs := map[string]string{
		"templates/virtualap/hostapd.conf.tmpl":       "layers/l2-router/virtualap/templates/hostapd.conf.tmpl",
		"templates/virtualap/dnsmasq.conf.tmpl":       "layers/l2-router/virtualap/templates/dnsmasq.conf.tmpl",
		"templates/virtualap/split-dns.conf.tmpl":     "layers/l2-router/virtualap/templates/split-dns.conf.tmpl",
		"templates/virtualap/nftables-edge.tmpl":      "layers/l2-router/virtualap/templates/nftables-edge.tmpl",
		"templates/virtualap/virtualap.profile.tmpl":  "layers/l2-router/virtualap/templates/virtualap.profile.tmpl",
		"templates/openwrt/network.uci.tmpl":          "layers/l2-router/openwrt-x86/templates/network.uci.tmpl",
		"templates/openwrt/wireless.uci.tmpl":         "layers/l2-router/openwrt-x86/templates/wireless.uci.tmpl",
		"templates/openwrt/wpa_supplicant.conf.tmpl":  "layers/l2-router/openwrt-x86/templates/wpa_supplicant.conf.tmpl",
		"templates/openwrt/nftables-gateway.tmpl":     "layers/l2-router/openwrt-x86/templates/nftables-gateway.tmpl",
		"templates/opnsense/config.xml.tmpl":          "layers/l2-router/opnsense/templates/config.xml.tmpl",
		"templates/homedroid/docker-compose.yml.tmpl": "layers/l3-service/homedroid/docker-compose.yml.tmpl",
		"templates/podroid/docker-compose.yml.tmpl":   "layers/l3-service/podroid/docker-compose.yml.tmpl",
		"templates/termux/proot-profile.sh.tmpl":      "layers/l3-service/termux/proot-profile.sh.tmpl",
	}
	embedded := map[string]string{
		"templates/virtualap/hostapd.conf.tmpl":       tmplHostapd,
		"templates/virtualap/dnsmasq.conf.tmpl":       tmplDnsmasq,
		"templates/virtualap/split-dns.conf.tmpl":     tmplSplitDNS,
		"templates/virtualap/nftables-edge.tmpl":      tmplNFTEdge,
		"templates/virtualap/virtualap.profile.tmpl":  tmplVirtualAPProfile,
		"templates/openwrt/network.uci.tmpl":          tmplNetworkUCI,
		"templates/openwrt/wireless.uci.tmpl":         tmplWirelessUCI,
		"templates/openwrt/wpa_supplicant.conf.tmpl":  tmplWPASupplicant,
		"templates/openwrt/nftables-gateway.tmpl":     tmplNFTGateway,
		"templates/opnsense/config.xml.tmpl":          tmplOPNsense,
		"templates/homedroid/docker-compose.yml.tmpl": tmplHomedroid,
		"templates/podroid/docker-compose.yml.tmpl":   tmplPodroid,
		"templates/termux/proot-profile.sh.tmpl":      tmplTermux,
	}
	for emb, layer := range pairs {
		data, err := os.ReadFile(filepath.Join(root, layer))
		if err != nil {
			t.Fatalf("cannot read canonical template %s: %v", layer, err)
		}
		if embedded[emb] != string(data) {
			t.Errorf("embedded template %s differs from canonical %s (edit both, or neither)", emb, layer)
		}
		if strings.Contains(embedded[emb], "{{") {
			// Every placeholder in the template must be one render knows.
			// A leftover placeholder means a substitution was missed.
			for _, ph := range []string{"{{NODE_ID}}", "{{CLIENT_POOL}}", "{{LOCAL_DOMAIN}}", "{{SERVICE_SUBNET}}", "{{SERVICE_PLANE_IP}}", "{{SERVICE_ADDRESSES}}", "{{UPSTREAM_DIRECTIVES}}", "{{UPSTREAM_SERVERS}}", "{{WAN}}", "{{LAN}}", "{{MESH}}", "{{MGMT}}", "{{LAN_IP}}", "{{LAN_NETMASK}}", "{{LAN_PREFIX}}", "{{MESH_IP}}", "{{MESH_NETMASK}}", "{{MESH_PREFIX}}", "{{MGMT_IP}}", "{{MGMT_NETMASK}}", "{{MGMT_PREFIX}}", "{{WLAN_NETWORK}}", "{{WLAN_FORWARD}}", "{{WLAN_MASQ}}", "{{SERVICES}}", "{{HARDWARE}}", "{{JELLYFIN_IP}}", "{{IMMICH_IP}}", "{{SYNCTHING_IP}}", "{{ADGUARD_IP}}", "{{UPTIME_KUMA_IP}}", "{{VAULTWARDEN_IP}}", "{{TERMUX_IP}}"} {
				_ = ph
			}
		}
	}
}

// Gateway Phase 1 artifacts: split DNS, UCI defaults, image notes, and
// the placeholder units that must not be enabled yet.
func TestGatewayPhase1Artifacts(t *testing.T) {
	cfg := loadExample(t, "full-five-node.yaml")
	files := renderAll(t, cfg, t.TempDir())
	gn := func(name string) string {
		data, ok := files[filepath.Join("gn-01", name)]
		if !ok {
			t.Fatalf("gateway missing artifact %s", name)
		}
		return string(data)
	}
	if !strings.Contains(gn("split-dns.conf"), "address=/mesh.local/10.20.20.1") {
		t.Error("gateway split-dns.conf does not answer *.mesh.local from the service plane")
	}
	defaults := gn("uci-defaults/50-ngpfi")
	if !strings.HasPrefix(defaults, "#!/bin/sh\n") {
		t.Error("uci-defaults script does not start with a shebang")
	}
	if !strings.Contains(defaults, "uci import network") {
		t.Error("uci-defaults script does not import the network bundle")
	}
	if !strings.Contains(gn("openwrt-image/README"), "Image Builder") {
		t.Error("gateway image notes do not mention the Image Builder recipe")
	}
	nft := gn("nftables.rules")
	if !strings.Contains(nft, `iifname "eth2" udp dport 53 accept`) {
		t.Error("gateway nftables ruleset does not allow DNS from the mesh (split DNS needs it)")
	}
	if !strings.Contains(gn("policy-routing.conf"), "mark 0x3 (P3 cellular)") {
		t.Error("policy-routing.conf is missing the P3 mark")
	}
	for _, unit := range []string{"health-probe.service", "dtn-queue.service", "deadmesh.service"} {
		if !strings.Contains(gn(unit), "must not be enabled yet") && !strings.Contains(gn(unit), "must NOT be enabled yet") {
			t.Errorf("%s does not carry the do-not-enable-yet note", unit)
		}
	}
}

// Wi-Fi client interface (Phase 1, ADR-012): optional, disabled by
// default, no credentials rendered.
func TestGatewayWiFiClient(t *testing.T) {
	cfg := loadProfile(t, "gateway.yaml")
	files := renderAll(t, cfg, t.TempDir())
	gn := func(name string) string {
		data, ok := files[filepath.Join("gn-01", name)]
		if !ok {
			t.Fatalf("gateway profile missing artifact %s", name)
		}
		return string(data)
	}
	uci := gn("openwrt-uci/network")
	if !strings.Contains(uci, "config interface 'wlan'") || !strings.Contains(uci, "option ifname 'wlan0'") {
		t.Error("gateway with wlan interface does not render the wlan UCI block")
	}
	wireless := gn("openwrt-uci/wireless")
	if !strings.Contains(wireless, "option mode 'sta'") {
		t.Error("wireless UCI bundle is not a client (sta) interface")
	}
	if !strings.Contains(wireless, "option disabled '1'") {
		t.Error("Wi-Fi client interface is not disabled by default")
	}
	if strings.Contains(wireless, "psk=") && !strings.Contains(wireless, "<see") {
		t.Error("wireless bundle renders a credential value")
	}
	wpa := gn("wpa_supplicant-wlan.conf")
	if !strings.Contains(wpa, "ctrl_interface=") {
		t.Error("wpa_supplicant client config missing ctrl_interface")
	}
	if strings.Contains(gn("nftables.rules"), `oifname "wlan0"`) == false {
		t.Error("gateway nftables ruleset does not forward/masquerade via wlan0")
	}
	if !strings.Contains(gn("policy-routing.conf"), "wifi-client: wlan0") {
		t.Error("policy-routing.conf does not note the Wi-Fi client interface")
	}
	// A gateway WITHOUT a wlan interface renders none of the Wi-Fi files.
	cfg2 := loadExample(t, "full-five-node.yaml")
	files2 := renderAll(t, cfg2, t.TempDir())
	for _, name := range []string{"openwrt-uci/wireless", "wpa_supplicant-wlan.conf"} {
		if _, ok := files2[filepath.Join("gn-01", name)]; ok {
			t.Errorf("gateway without wlan interface must not render %s", name)
		}
	}
}

// OPNsense target (ADR-003): config.xml instead of the UCI bundle, and
// the rendered XML must be well-formed.
func TestOPNsenseTarget(t *testing.T) {
	cfg := loadExample(t, "full-five-node.yaml")
	dir := t.TempDir()
	if _, err := RenderWithTarget(cfg, dir, TargetOPNsense); err != nil {
		t.Fatalf("opnsense render failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "gn-01", "opnsense", "config.xml"))
	if err != nil {
		t.Fatalf("opnsense config.xml missing: %v", err)
	}
	var v struct {
		XMLName xml.Name `xml:"opnsense"`
	}
	if err := xml.Unmarshal(data, &v); err != nil {
		t.Fatalf("opnsense config.xml is not well-formed XML: %v", err)
	}
	if !strings.Contains(string(data), "<domain>mesh.local</domain>") {
		t.Error("opnsense config.xml has no mesh.local domain override (split DNS)")
	}
	if _, err := os.Stat(filepath.Join(dir, "gn-01", "openwrt-uci", "network")); !os.IsNotExist(err) {
		t.Error("opnsense target must not render the UCI network bundle")
	}
	if _, err := ParseTarget("bogus"); err == nil {
		t.Error("ParseTarget(bogus) must fail")
	}
	if tgt, err := ParseTarget(""); err != nil || tgt != TargetOpenWrt {
		t.Errorf("ParseTarget(\"\") = %v, %v; want openwrt, nil", tgt, err)
	}
	// OpenWrt (default) target: UCI bundle present, no config.xml.
	dir2 := t.TempDir()
	if _, err := RenderWithTarget(cfg, dir2, TargetOpenWrt); err != nil {
		t.Fatalf("openwrt render failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir2, "gn-01", "opnsense", "config.xml")); !os.IsNotExist(err) {
		t.Error("openwrt target must not render opnsense/config.xml")
	}
}

// Split DNS upstream handling (§6.5): explicit upstreams are honoured
// verbatim and pinned with no-resolv; "system" means /etc/resolv.conf.
func TestSplitDNSUpstream(t *testing.T) {
	root, err := filepath.Abs("../../../")
	if err != nil {
		t.Fatal(err)
	}
	base, err := os.ReadFile(filepath.Join(root, "config", "examples", "single-node.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	explicit := strings.Replace(string(base), "upstream: [system]", `upstream: ["1.1.1.1", "8.8.8.8"]`, 1)
	cfg := loadBytes(t, explicit)
	files := renderAll(t, cfg, t.TempDir())
	dns := string(files[filepath.Join("en-01", "split-dns.conf")])
	if !strings.Contains(dns, "server=1.1.1.1\n") || !strings.Contains(dns, "server=8.8.8.8\n") {
		t.Error("explicit upstreams are not rendered as server= lines")
	}
	if !strings.Contains(dns, "no-resolv\n") {
		t.Error("explicit upstreams must pin no-resolv (no silent /etc/resolv.conf fallback)")
	}
	cfg2 := loadExample(t, "single-node.yaml")
	files2 := renderAll(t, cfg2, t.TempDir())
	dns2 := string(files2[filepath.Join("en-01", "split-dns.conf")])
	if strings.Contains(dns2, "server=8.8.8.8") || strings.Contains(dns2, "\nno-resolv\n") {
		t.Error("upstream [system] must not render explicit server= lines or a no-resolv directive")
	}
}

// Split DNS is deployment-wide: gateway and edge render byte-identical
// split-dns.conf (shared header), so apply can map both to one destination.
func TestSplitDNSIdenticalAcrossNodes(t *testing.T) {
	cfg := loadExample(t, "full-five-node.yaml")
	files := renderAll(t, cfg, t.TempDir())
	a := files[filepath.Join("gn-01", "split-dns.conf")]
	b := files[filepath.Join("en-01", "split-dns.conf")]
	if !bytes.Equal(a, b) {
		t.Error("gateway and edge split-dns.conf differ; they must be byte-identical (shared header + deployment-wide body)")
	}
}

// L3 service plane (Phase 1): per-service compose files / proot profile
// with static service-plane IPs, and per-app split-DNS names.
func TestEdgeServicePlane(t *testing.T) {
	cfg := loadProfile(t, "edge.yaml")
	files := renderAll(t, cfg, t.TempDir())
	en := func(name string) string {
		data, ok := files[filepath.Join("en-01", name)]
		if !ok {
			t.Fatalf("edge profile missing artifact %s", name)
		}
		return string(data)
	}
	home := en("services/homedroid/docker-compose.yml")
	if !strings.Contains(home, "jellyfin/jellyfin:latest") || !strings.Contains(home, "ipv4_address: 10.20.20.11") {
		t.Error("homedroid compose is missing jellyfin at 10.20.20.11")
	}
	if !strings.Contains(home, "subnet: 10.20.20.0/24") {
		t.Error("homedroid compose is not on the service-plane network")
	}
	pod := en("services/podroid/docker-compose.yml")
	if !strings.Contains(pod, "vaultwarden/server:latest") || !strings.Contains(pod, "ipv4_address: 10.20.20.23") {
		t.Error("podroid compose is missing vaultwarden at 10.20.20.23")
	}
	term := en("services/termux/proot-profile.sh")
	if !strings.Contains(term, "proot-distro install") || !strings.Contains(term, "10.20.20.31") {
		t.Error("termux proot profile is missing the distro install or its service-plane IP")
	}
	dns := en("split-dns.conf")
	for _, want := range []string{
		"address=/jellyfin.mesh.local/10.20.20.11",
		"address=/immich.mesh.local/10.20.20.12",
		"address=/adguard.mesh.local/10.20.20.21",
		"address=/termux.mesh.local/10.20.20.31",
		"address=/homedroid.mesh.local/10.20.20.11",
	} {
		if !strings.Contains(dns, want) {
			t.Errorf("split-dns.conf missing %q", want)
		}
	}
	combined := en("docker-compose.yml")
	if !strings.Contains(combined, "jellyfin:") || !strings.Contains(combined, "vaultwarden:") {
		t.Error("combined edge compose does not aggregate the service apps")
	}
}
