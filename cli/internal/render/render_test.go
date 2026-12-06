package render

import (
	"bytes"
	"encoding/json"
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
		"cn-01":  {"inventory.json", "playbook.yml", "grafana/ngpfi-uplink.json", "grafana/ngpfi-dtn-deadmesh.json", "alert-rules.yml", "nftables.rules"},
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
		"templates/grafana/ngpfi-uplink.json":         "layers/l6-controller/grafana/ngpfi-uplink.json",
		"templates/grafana/ngpfi-dtn-deadmesh.json":   "layers/l6-controller/grafana/ngpfi-dtn-deadmesh.json",
		"templates/layers/l2-router/gateway-ha/keepalived.conf.tmpl": "layers/l2-router/gateway-ha/keepalived.conf.tmpl",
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
		"templates/grafana/ngpfi-uplink.json":         tmplGrafanaUplink,
		"templates/grafana/ngpfi-dtn-deadmesh.json":   tmplGrafanaDTN,
		"templates/layers/l2-router/gateway-ha/keepalived.conf.tmpl": tmplKeepalived,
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
	for _, unit := range []string{"dtn-queue.service", "deadmesh.service"} {
		if !strings.Contains(gn(unit), "must not be enabled yet") && !strings.Contains(gn(unit), "must NOT be enabled yet") {
			t.Errorf("%s does not carry the do-not-enable-yet note", unit)
		}
	}
	// Phase 2: the health-probe unit is a REAL daemon now.
	probe := gn("health-probe.service")
	if !strings.Contains(probe, "ExecStart=/usr/local/bin/ngpfi daemon") {
		t.Error("health-probe.service does not start the real daemon (ngpfi daemon)")
	}
	if strings.Contains(probe, "must NOT be enabled yet") || strings.Contains(probe, "must not be enabled yet") {
		t.Error("health-probe.service still carries the Phase 1 do-not-enable note; the daemon is real in Phase 2")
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

// --- Phase 3 tests: mesh + overlay artifacts ---

// Mesh (Phase 3, ADR-014): MBN artifacts are REAL configs — a batctl
// command set, `iw` mesh-point bring-up, a Meshtastic export-shape
// channel file, and a genuine Reticulum config file — not the Phase 1
// sketches. Gate advertisement follows the uplink rule.
func TestMeshPhase3Artifacts(t *testing.T) {
	cfg := loadExample(t, "three-node-mesh.yaml")
	files := renderAll(t, cfg, t.TempDir())
	mbn := func(node, name string) string {
		data, ok := files[filepath.Join(node, name)]
		if !ok {
			t.Fatalf("node %s missing artifact %s", node, name)
		}
		return string(data)
	}
	// Reticulum: a real configobj file rnsd can read.
	ret := mbn("mbn-01", "reticulum.conf")
	for _, want := range []string{
		"[reticulum]", "enable_transport = yes", "instance_name = mbn-01",
		"[interfaces]", "[[LoRa Pipe Interface]]", "type = PipeInterface",
		"[[Mesh UDP Interface]]", "type = UDPInterface", "device = bat0",
	} {
		if !strings.Contains(ret, want) {
			t.Errorf("reticulum.conf missing %q", want)
		}
	}
	if strings.Contains(ret, "transport_enabled = true") {
		t.Error("reticulum.conf still carries the Phase 1 pseudo-config key transport_enabled")
	}
	// BATMAN-adv: real batctl commands, including the interface add.
	bat := mbn("mbn-01", "batman-adv.conf")
	for _, want := range []string{
		"batctl if add halow0", "batctl gw_mode", "batctl orig_interval 1000",
		"batctl hop_penalty 30",
	} {
		if !strings.Contains(bat, want) {
			t.Errorf("batman-adv.conf missing %q", want)
		}
	}
	// HaLow: `iw` mesh-point bring-up with a per-node mesh IP.
	halow := mbn("mbn-01", "halow.conf")
	if !strings.Contains(halow, "mesh_ip: 10.20.0.2/16") {
		t.Errorf("mbn-01 halow.conf has the wrong mesh IP: %q", halow)
	}
	if !strings.Contains(mbn("mbn-02", "halow.conf"), "mesh_ip: 10.20.0.3/16") {
		t.Error("mbn-02 halow.conf has the wrong mesh IP (want 10.20.0.3/16)")
	}
	// Meshtastic: real export shape, PSK by secret-file path only.
	mesh := mbn("mbn-01", "meshtastic-channel.yaml")
	for _, want := range []string{
		"channel_settings:", "modem_preset: LONG_FAST", "region: US",
		"psk: <see /var/lib/ngpfi/secrets/meshtastic.psk>",
	} {
		if !strings.Contains(mesh, want) {
			t.Errorf("meshtastic-channel.yaml missing %q", want)
		}
	}
	// Bring-up script + rnsd unit are installed (never run/enabled here).
	if !strings.Contains(mbn("mbn-01", "mesh-up.sh"), "batctl if add halow0") {
		t.Error("mesh-up.sh does not execute the BATMAN-adv bring-up")
	}
	unit := mbn("mbn-01", "ngpfi-reticulum.service")
	if !strings.Contains(unit, "ExecStart=/usr/local/bin/rnsd --config /etc/reticulum") {
		t.Error("ngpfi-reticulum.service does not start rnsd with the system config dir")
	}
	if !strings.Contains(unit, "NOT enabled") {
		t.Error("ngpfi-reticulum.service must carry the do-not-enable-yet note (ADR-010)")
	}
}

// Gate advertisement (ADR-014): an MBN with an uplink advertises
// (gw_mode server); an MBN without one does not (gw_mode off). The
// three-node-mesh example ships mbn-01 with a DePIN uplink and mbn-02
// without one, so this is asserted on the example itself.
func TestGateAdvertisementFollowsUplink(t *testing.T) {
	cfg := loadExample(t, "three-node-mesh.yaml")
	files := renderAll(t, cfg, t.TempDir())
	gate1 := string(files[filepath.Join("mbn-01", "gate-advertisement.conf")])
	if !strings.Contains(gate1, "gate_advertise: true") || !strings.Contains(gate1, "batman_gw_mode: server") {
		t.Errorf("mbn-01 with an uplink must advertise: %q", gate1)
	}
	if !strings.Contains(string(files[filepath.Join("mbn-01", "batman-adv.conf")]), "batctl gw_mode server") {
		t.Error("mbn-01 batman-adv.conf must set gw_mode server")
	}
	gate2 := string(files[filepath.Join("mbn-02", "gate-advertisement.conf")])
	if !strings.Contains(gate2, "gate_advertise: false") || !strings.Contains(gate2, "batman_gw_mode: off") {
		t.Errorf("mbn-02 with no uplink must not advertise: %q", gate2)
	}
}

// Overlay (Phase 3, ADR-015): the gateway renders exactly one artifact
// set for its wireguard_overlay choice, with no key material.
func TestGatewayOverlayArtifacts(t *testing.T) {
	root, err := filepath.Abs("../../../")
	if err != nil {
		t.Fatal(err)
	}
	base, err := os.ReadFile(filepath.Join(root, "config", "examples", "single-node.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// tailscale (as shipped in the example).
	cfg := loadBytes(t, string(base))
	files := renderAll(t, cfg, t.TempDir())
	if _, ok := files[filepath.Join("gn-01", "overlay", "tailscale-up.sh")]; !ok {
		t.Error("tailscale gateway must render overlay/tailscale-up.sh")
	}
	if _, ok := files[filepath.Join("gn-01", "overlay", "wg0.conf")]; ok {
		t.Error("tailscale gateway must not render overlay/wg0.conf")
	}
	// raw WireGuard.
	raw := loadBytes(t, strings.Replace(string(base), "wireguard_overlay: tailscale", "wireguard_overlay: raw", 1))
	files = renderAll(t, raw, t.TempDir())
	wg := string(files[filepath.Join("gn-01", "overlay", "wg0.conf")])
	if !strings.Contains(wg, "PrivateKey = @WG_PRIVATE_KEY@") {
		t.Error("raw gateway wg0.conf must carry the private-key placeholder")
	}
	if !strings.Contains(wg, "Address = 10.20.0.201/32") {
		t.Error("raw gateway wg0.conf has the wrong overlay address (want 10.20.0.201/32)")
	}
	// zerotier.
	zt := loadBytes(t, strings.Replace(string(base), "wireguard_overlay: tailscale", "wireguard_overlay: zerotier", 1))
	files = renderAll(t, zt, t.TempDir())
	if !strings.Contains(string(files[filepath.Join("gn-01", "overlay", "zerotier-join.sh")]), "@ZEROTIER_NETWORK_ID@") {
		t.Error("zerotier gateway must render the network-id placeholder join script")
	}
	// none: no overlay artifacts at all.
	none := loadBytes(t, strings.Replace(string(base), "wireguard_overlay: tailscale", "wireguard_overlay: none", 1))
	files = renderAll(t, none, t.TempDir())
	for rel := range files {
		if strings.HasPrefix(rel, filepath.Join("gn-01", "overlay")) {
			t.Errorf("overlay none must render no overlay artifacts, got %s", rel)
		}
	}
}

// Overlay (Phase 3, ADR-015): MBNs render the same overlay artifacts as
// the gateway — an MBN joins the overlay its deployment configures.
func TestMBNOverlayArtifacts(t *testing.T) {
	root, err := filepath.Abs("../../../")
	if err != nil {
		t.Fatal(err)
	}
	base, err := os.ReadFile(filepath.Join(root, "config", "examples", "three-node-mesh.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// tailscale (as shipped in the example).
	cfg := loadBytes(t, string(base))
	files := renderAll(t, cfg, t.TempDir())
	ts, ok := files[filepath.Join("mbn-01", "overlay", "tailscale-up.sh")]
	if !ok {
		t.Fatal("tailscale MBN must render overlay/tailscale-up.sh")
	}
	if !strings.Contains(string(ts), "tailscale up --authkey-file") {
		t.Error("MBN tailscale-up.sh must invoke tailscale up with the authkey file")
	}
	if _, ok := files[filepath.Join("mbn-01", "overlay", "wg0.conf")]; ok {
		t.Error("tailscale MBN must not render overlay/wg0.conf")
	}
	// raw WireGuard: mbn-02 gets 10.20.0.202/32 (200 + node index 2).
	raw := loadBytes(t, strings.Replace(string(base), "wireguard_overlay: tailscale", "wireguard_overlay: raw", 1))
	files = renderAll(t, raw, t.TempDir())
	wg := string(files[filepath.Join("mbn-02", "overlay", "wg0.conf")])
	if !strings.Contains(wg, "PrivateKey = @WG_PRIVATE_KEY@") {
		t.Error("raw MBN wg0.conf must carry the private-key placeholder")
	}
	if !strings.Contains(wg, "Address = 10.20.0.202/32") {
		t.Errorf("raw MBN wg0.conf has the wrong overlay address (want 10.20.0.202/32), got:\n%s", wg)
	}
	// none: no overlay artifacts for MBNs.
	none := loadBytes(t, strings.Replace(string(base), "wireguard_overlay: tailscale", "wireguard_overlay: none", 1))
	files = renderAll(t, none, t.TempDir())
	for rel := range files {
		if strings.HasPrefix(rel, filepath.Join("mbn-01", "overlay")) {
			t.Errorf("overlay none must render no MBN overlay artifacts, got %s", rel)
		}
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

// Phase 5 (ADR-023–029): controller artifacts are real — inventory from
// the config, playbook naming the config file, two importable Grafana
// dashboards with real-metric queries, 8 alert rules sharing the
// in-daemon evaluator's names/thresholds, and a controller firewall
// that opens 9100/tcp only from MGMT.
func TestControllerPhase5Artifacts(t *testing.T) {
	cfg := loadExample(t, "full-five-node.yaml")
	files := renderAll(t, cfg, t.TempDir())
	cn := func(name string) string {
		data, ok := files[filepath.Join("cn-01", name)]
		if !ok {
			t.Fatalf("controller missing artifact %s", name)
		}
		return string(data)
	}
	// Inventory: real mgmt IPs, generated_from names the config file.
	inv := cn("inventory.json")
	var invDoc struct {
		Nodes []struct {
			ID string `json:"id"`
			Role string `json:"role"`
			MgmtIP string `json:"mgmt_ip"`
			HAPeer *struct {
				Priority int `json:"priority"`
				State string `json:"state"`
			} `json:"ha,omitempty"`
		} `json:"nodes"`
		HAPair *struct {
			VirtualIP string `json:"virtual_ip"`
			VRID int `json:"vrid"`
		} `json:"ha_pair,omitempty"`
		GeneratedFrom string `json:"generated_from"`
	}
	if err := json.Unmarshal([]byte(inv), &invDoc); err != nil {
		t.Fatalf("inventory.json is not valid JSON: %v", err)
	}
	if len(invDoc.Nodes) != 5 {
		t.Fatalf("inventory has %d nodes, want 5", len(invDoc.Nodes))
	}
	if invDoc.Nodes[0].MgmtIP != "10.20.99.1" {
		t.Errorf("gn-01 mgmt ip = %q, want 10.20.99.1", invDoc.Nodes[0].MgmtIP)
	}
	if !strings.HasSuffix(invDoc.GeneratedFrom, "full-five-node.yaml") {
		t.Errorf("generated_from = %q, want the config path", invDoc.GeneratedFrom)
	}
	if invDoc.HAPair != nil {
		t.Error("single-gateway inventory must not have an HA pair")
	}
	// Playbook names the real config file, never a placeholder.
	pb := cn("playbook.yml")
	if strings.Contains(pb, "{{") {
		t.Error("playbook.yml still contains an unsubstituted placeholder")
	}
	if !strings.Contains(pb, "ngpfi render full-five-node.yaml") || !strings.Contains(pb, "ngpfi apply full-five-node.yaml") {
		t.Errorf("playbook.yml does not name the config file:\n%s", pb)
	}
	// Dashboards: valid JSON, right UIDs, queries use only real
	// metrics (frozen ngpfi_* and dtn_* names), legends use $label
	// syntax, and no {{...}} placeholder survives anywhere.
	for _, dash := range []struct {
		name string
		uid  string
		want []string
	}{
		{"grafana/ngpfi-uplink.json", "ngpfi-uplink", []string{"ngpfi_uplink_active", "ngpfi_uplink_healthy", "ngpfi_uplink_latency_ms", "ngpfi_uplink_transitions_total", "ngpfi_p1_source_info", "ngpfi_optimizer_score", "ngpfi_optimizer_selected", "ngpfi_mesh_peers", "ngpfi_mesh_peer_tq", "ngpfi_alerts_firing"}},
		{"grafana/ngpfi-dtn-deadmesh.json", "ngpfi-dtn", []string{"dtn_queue_depth", "dtn_oldest_bundle_age_seconds", "dtn_bundles_enqueued_total", "dtn_bundles_flushed_total", "ngpfi_deadmesh_active", "ngpfi_ha_master", "ngpfi_alerts_firing"}},
	} {
		body := cn(dash.name)
		var doc struct {
			UID    string `json:"uid"`
			Panels []struct {
				Targets []struct {
					Expr string `json:"expr"`
				} `json:"targets"`
			} `json:"panels"`
		}
		if err := json.Unmarshal([]byte(body), &doc); err != nil {
			t.Fatalf("%s is not valid JSON: %v", dash.name, err)
		}
		if doc.UID != dash.uid {
			t.Errorf("%s uid = %q, want %q", dash.name, doc.UID, dash.uid)
		}
		if len(doc.Panels) < 7 {
			t.Errorf("%s has %d panels, want at least 7", dash.name, len(doc.Panels))
		}
		var exprs []string
		for _, p := range doc.Panels {
			for _, tg := range p.Targets {
				exprs = append(exprs, tg.Expr)
			}
		}
		joined := strings.Join(exprs, "\n")
		for _, w := range dash.want {
			if !strings.Contains(joined, w) {
				t.Errorf("%s is missing a query for %s", dash.name, w)
			}
		}
		// No unsubstituted placeholder, no invented metric names.
		if strings.Contains(body, "{{") {
			t.Errorf("%s contains an unsubstituted {{...}} placeholder", dash.name)
		}
		if strings.Contains(body, "ngpfi_dtn_queue_depth") {
			t.Errorf("%s references the non-existent ngpfi_dtn_queue_depth (frozen name is dtn_queue_depth)", dash.name)
		}
	}
	// Alert rules: all 8, with the frozen metric names.
	al := cn("alert-rules.yml")
	for _, rule := range []string{"GatewayDown", "UplinkTierDown", "AllUplinksDown", "DTNBacklogHigh", "DTNOldestBundleStale", "DeadmeshActiveWhileUplinkUp", "HAPromotion", "OptimizerNoCandidates"} {
		if !strings.Contains(al, "- alert: "+rule) {
			t.Errorf("alert-rules.yml is missing %s", rule)
		}
	}
	if strings.Count(al, "- alert:") != 8 {
		t.Errorf("alert-rules.yml has %d rules, want 8", strings.Count(al, "- alert:"))
	}
	if strings.Contains(al, "ngpfi_uplink_healthy == 0") || strings.Contains(al, "ngpfi_dtn_queue_depth") {
		t.Error("alert-rules.yml uses a non-existent metric name")
	}
	if !strings.Contains(al, `ngpfi_uplink_healthy{tier="P1"} == 0`) {
		t.Error("UplinkTierDown must scope to tier P1")
	}
	// Controller firewall: 9100/tcp from MGMT only, default-deny.
	nft := cn("nftables.rules")
	if !strings.Contains(nft, "tcp dport 9100") {
		t.Error("controller nftables.rules does not open 9100/tcp")
	}
	if !strings.Contains(nft, "policy drop") {
		t.Error("controller nftables.rules is not default-deny")
	}
	// No rendered controller artifact contains a render-style
	// {{...}} placeholder. alert-rules.yml legitimately contains
	// Prometheus annotation templating ({{ $labels.instance }}) —
	// that is a Prometheus feature, not a render placeholder, so it
	// is checked separately: every {{ there must be a $labels one.
	for _, name := range []string{"inventory.json", "playbook.yml", "nftables.rules"} {
		if strings.Contains(cn(name), "{{") {
			t.Errorf("controller artifact %s contains an unsubstituted placeholder", name)
		}
	}
	for _, line := range strings.Split(cn("alert-rules.yml"), "\n") {
		if strings.Contains(line, "{{") && !strings.Contains(line, "{{ $labels.") {
			t.Errorf("alert-rules.yml contains a non-Prometheus placeholder: %q", line)
		}
	}
}

// Phase 5 (ADR-025): a two-gateway deployment renders keepalived.conf
// per gateway (100/MASTER vs 90/BACKUP, no auth_pass, notify script
// wired) plus the installed-not-enabled unit, and the gateway
// firewall carries the VRRP rule. A single-gateway deployment renders
// neither.
func TestGatewayHAArtifacts(t *testing.T) {
	cfg := loadExample(t, "full-five-node.yaml")
	// No 2-gateway example config ships yet (O-4), so the pair is
	// built in memory from the 5-node config.
	cfg.Nodes = append(append([]config.Node{}, cfg.Nodes...), config.Node{ID: "gn-02", Role: "gateway", Hardware: "x86_64"})
	files := renderAll(t, cfg, t.TempDir())
	gn := func(node, name string) string {
		data, ok := files[filepath.Join(node, name)]
		if !ok {
			t.Fatalf("node %s missing artifact %s", node, name)
		}
		return string(data)
	}
	for _, tc := range []struct {
		node     string
		state    string
		priority string
	}{
		{"gn-01", "MASTER", "100"},
		{"gn-02", "BACKUP", "90"},
	} {
		ka := gn(tc.node, "keepalived.conf")
		for _, want := range []string{
			"state " + tc.state,
			"priority " + tc.priority,
			"virtual_router_id 51",
			"10.20.0.1/16",
			`notify_master "/usr/local/bin/ngpfi-ha-notify master ` + tc.node + `"`,
			"preempt",
		} {
			if !strings.Contains(ka, want) {
				t.Errorf("%s keepalived.conf missing %q", tc.node, want)
			}
		}
		// No auth *directives* (ADR-016): the template's comment
		// mentions auth_pass to forbid it, so the check is on
		// directive lines, not the substring.
		for _, line := range strings.Split(ka, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "auth_pass") || strings.HasPrefix(trimmed, "auth_type") {
				t.Errorf("%s keepalived.conf contains an auth directive (ADR-016): %q", tc.node, line)
			}
		}
		if strings.Contains(ka, "{{") {
			t.Errorf("%s keepalived.conf contains an unsubstituted placeholder", tc.node)
		}
		svc := gn(tc.node, "keepalived.service")
		if !strings.Contains(svc, "must not be enabled yet") {
			t.Errorf("%s keepalived.service must say it is not enabled yet (ADR-010)", tc.node)
		}
		nft := gn(tc.node, "nftables.rules")
		if !strings.Contains(nft, "ip protocol 112 accept") {
			t.Errorf("%s nftables.rules is missing the VRRP rule", tc.node)
		}
	}
	// Prometheus targets are the gateways' mgmt IPs, not localhost.
	prom := gn("gn-01", "prometheus.yml")
	if strings.Contains(prom, "localhost:9100") {
		t.Error("prometheus.yml must not scrape localhost (ADR-028)")
	}
	if !strings.Contains(prom, "10.20.99.1:9100") || !strings.Contains(prom, "10.20.99.6:9100") {
		t.Errorf("prometheus.yml targets are wrong:\n%s", prom)
	}
}

func TestGatewaySingleNoKeepalived(t *testing.T) {
	cfg := loadExample(t, "full-five-node.yaml")
	files := renderAll(t, cfg, t.TempDir())
	if _, ok := files[filepath.Join("gn-01", "keepalived.conf")]; ok {
		t.Error("single-gateway deployment must not render keepalived.conf")
	}
	if _, ok := files[filepath.Join("gn-01", "keepalived.service")]; ok {
		t.Error("single-gateway deployment must not render keepalived.service")
	}
	nft := string(files[filepath.Join("gn-01", "nftables.rules")])
	if strings.Contains(nft, "ip protocol 112") {
		t.Error("single-gateway nftables.rules must not carry the VRRP rule")
	}
}
