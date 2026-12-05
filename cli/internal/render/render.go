// Package render turns a validated Config into per-node artifacts (§6.4).
// Output is deterministic: identical input produces byte-identical output —
// nodes are emitted in config order, maps are iterated in sorted key order,
// and no timestamps, random values, or absolute host paths are embedded.
// Secrets are never rendered: artifacts reference secret/env files by path
// only (§7.3).
//
// Phase 1: the L2/L3 artifact bodies live as templates under layers/ and
// are embedded here with go:embed — the template files under layers/ are
// the single source of truth; cli/internal/render/templates/ is a
// byte-identical mirror (go:embed cannot reach outside the package), and
// TestTemplatesMatchLayers pins the two together (ADR-009). Substitution is
// plain {{PLACEHOLDER}} replacement (no template engine), so nftables and
// UCI braces pass through untouched.
package render

import (
	_ "embed"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"ngpfi/cli/internal/config"
)

//go:embed templates/virtualap/hostapd.conf.tmpl
var tmplHostapd string

//go:embed templates/virtualap/dnsmasq.conf.tmpl
var tmplDnsmasq string

//go:embed templates/virtualap/split-dns.conf.tmpl
var tmplSplitDNS string

//go:embed templates/virtualap/nftables-edge.tmpl
var tmplNFTEdge string

//go:embed templates/virtualap/virtualap.profile.tmpl
var tmplVirtualAPProfile string

//go:embed templates/openwrt/network.uci.tmpl
var tmplNetworkUCI string

//go:embed templates/openwrt/wireless.uci.tmpl
var tmplWirelessUCI string

//go:embed templates/openwrt/wpa_supplicant.conf.tmpl
var tmplWPASupplicant string

//go:embed templates/openwrt/nftables-gateway.tmpl
var tmplNFTGateway string

//go:embed templates/opnsense/config.xml.tmpl
var tmplOPNsense string

//go:embed templates/homedroid/docker-compose.yml.tmpl
var tmplHomedroid string

//go:embed templates/podroid/docker-compose.yml.tmpl
var tmplPodroid string

//go:embed templates/termux/proot-profile.sh.tmpl
var tmplTermux string

// RenderTarget is the gateway target OS: "openwrt" (default, ADR-003) or
// "opnsense". Only gateway artifacts differ by target.
type RenderTarget string

const (
	TargetOpenWrt  RenderTarget = "openwrt"
	TargetOPNsense RenderTarget = "opnsense"
)

// ParseTarget validates a --target value.
func ParseTarget(s string) (RenderTarget, error) {
	switch s {
	case "", "openwrt":
		return TargetOpenWrt, nil
	case "opnsense":
		return TargetOPNsense, nil
	default:
		return "", fmt.Errorf("unknown render target %q (want openwrt|opnsense)", s)
	}
}

// Render writes artifacts for every node in cfg to outDir/<node-id>/.
// It is idempotent: files whose content is unchanged are left untouched,
// and re-rendering produces no diff.
func Render(cfg *config.Config, outDir string) ([]string, error) {
	return RenderWithTarget(cfg, outDir, TargetOpenWrt)
}

// RenderWithTarget is Render with an explicit gateway target.
func RenderWithTarget(cfg *config.Config, outDir string, target RenderTarget) ([]string, error) {
	var written []string
	for _, n := range cfg.Nodes {
		dir := filepath.Join(outDir, n.ID)
		files, err := artifactsFor(cfg, &n, target)
		if err != nil {
			return written, err
		}
		names := make([]string, 0, len(files))
		for name := range files {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			p := filepath.Join(dir, name)
			if err := writeIfChanged(p, files[name]); err != nil {
				return written, err
			}
			written = append(written, filepath.Join(n.ID, name))
		}
	}
	sort.Strings(written)
	return written, nil
}

func writeIfChanged(path, content string) error {
	if existing, err := os.ReadFile(path); err == nil && string(existing) == content {
		return nil // idempotent: unchanged
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

// sharedHeader is the render header for deployment-wide artifacts whose
// content is identical on every node (currently split-dns.conf). A
// per-node header would make two artifacts map to one destination with
// different bytes, and apply would flip the file on every run.
func sharedHeader(artifact string) string {
	return "# NGP-FI generated artifact — DO NOT EDIT BY HAND\n" +
		"# scope: deployment-wide (identical on gateway and edge nodes)\n# artifact: " + artifact + "\n" +
		"# Regenerate with: ngpfi render <config>\n"
}

func header(nodeID, artifact string) string {
	return "# NGP-FI generated artifact — DO NOT EDIT BY HAND\n" +
		"# node: " + nodeID + "\n# artifact: " + artifact + "\n" +
		"# Regenerate with: ngpfi render <config>\n"
}

// substitute replaces {{KEY}} placeholders; unknown placeholders are left
// in place so a template/vars mismatch is visible, never silent.
func substitute(tmpl string, vars map[string]string) string {
	for k, v := range vars {
		tmpl = strings.ReplaceAll(tmpl, "{{"+k+"}}", v)
	}
	return tmpl
}

// firstHost returns the first usable host address of a CIDR (network+1)
// plus its netmask/prefix, e.g. ("10.20.10.1", "255.255.255.0", 24).
func firstHost(cidr string) (ip, mask string, prefix int, err error) {
	_, ipnet, err := net.ParseCIDR(cidr)
	if err != nil {
		return "", "", 0, err
	}
	ones, _ := ipnet.Mask.Size()
	base := ipnet.IP.To4()
	if base == nil {
		return "", "", 0, fmt.Errorf("%q is not an IPv4 CIDR", cidr)
	}
	host := make(net.IP, len(base))
	copy(host, base)
	host[3]++
	return host.String(), net.IP(ipnet.Mask).String(), ones, nil
}

// serviceIP returns base+offset inside the service subnet, e.g. the
// service-plane resolver is base+1 (10.20.20.1).
func serviceIP(subnet string, offset int) (string, error) {
	_, ipnet, err := net.ParseCIDR(subnet)
	if err != nil {
		return "", err
	}
	base := ipnet.IP.To4()
	if base == nil {
		return "", fmt.Errorf("%q is not an IPv4 CIDR", subnet)
	}
	ip := make(net.IP, len(base))
	copy(ip, base)
	ip[3] += byte(offset)
	return ip.String(), nil
}

// serviceApp is one addressable app on the service plane.
type serviceApp struct {
	Name   string // DNS name under the local domain
	Image  string // container image (compose files only)
	Offset int    // last-octet offset inside the service subnet
}

// serviceApps is the fixed L3 app table (§14.1): every app gets a static
// service-plane IP so split DNS can address it by name. Homedroid .11–.13,
// Podroid .21–.23, Termux .31; .1 is the service-plane resolver/gateway.
var serviceApps = map[string][]serviceApp{
	"homedroid": {
		{Name: "jellyfin", Image: "jellyfin/jellyfin:latest", Offset: 11},
		{Name: "immich", Image: "ghcr.io/immich-app/immich-server:latest", Offset: 12},
		{Name: "syncthing", Image: "syncthing/syncthing:latest", Offset: 13},
	},
	"podroid": {
		{Name: "adguard", Image: "adguard/adguardhome:latest", Offset: 21},
		{Name: "uptime-kuma", Image: "louislam/uptime-kuma:latest", Offset: 22},
		{Name: "vaultwarden", Image: "vaultwarden/server:latest", Offset: 23},
	},
}

// servicePlaneIP is the service-plane resolver/gateway address (.1).
func servicePlaneIP(cfg *config.Config) string {
	ip, err := serviceIP(cfg.Network.ServiceSubnet, 1)
	if err != nil {
		return "10.20.20.1"
	}
	return ip
}

// dnsAddressBlock renders the per-app/per-service `address=` lines for
// the whole deployment: split DNS must answer every service name from any
// resolver in the mesh (gateway or edge), so the block is the union of
// services configured on all nodes, sorted by service then app name.
func dnsAddressBlock(cfg *config.Config) string {
	seen := map[string]bool{}
	var services []string
	for _, n := range cfg.Nodes {
		for _, svc := range n.Services {
			if !seen[svc] {
				seen[svc] = true
				services = append(services, svc)
			}
		}
	}
	sort.Strings(services)
	var b strings.Builder
	for _, svc := range services {
		apps, ok := serviceApps[svc]
		if !ok { // termux: single host, no container table
			if svc == "termux" {
				if ip, err := serviceIP(cfg.Network.ServiceSubnet, 31); err == nil {
					fmt.Fprintf(&b, "address=/termux.%s/%s\n", cfg.Network.DNS.LocalDomain, ip)
				}
			}
			continue
		}
		for _, app := range apps {
			ip, err := serviceIP(cfg.Network.ServiceSubnet, app.Offset)
			if err != nil {
				continue
			}
			fmt.Fprintf(&b, "address=/%s.%s/%s\n", app.Name, cfg.Network.DNS.LocalDomain, ip)
		}
		if ip, err := serviceIP(cfg.Network.ServiceSubnet, apps[0].Offset); err == nil {
			fmt.Fprintf(&b, "address=/%s.%s/%s\n", svc, cfg.Network.DNS.LocalDomain, ip)
		}
	}
	return b.String()
}

// upstreamBlock renders the dnsmasq upstream directives for cfg. Upstream
// "system" (the default) means "read /etc/resolv.conf": no server= lines
// and no no-resolv. An explicit upstream list is honoured verbatim and
// pinned with no-resolv + strict-order so a dead uplink cannot silently
// fall back to the host resolver (§6.5).
func upstreamBlock(cfg *config.Config) (directives, servers string) {
	var ups []string
	for _, u := range cfg.Network.DNS.Upstream {
		if u != "" && u != "system" {
			ups = append(ups, u)
		}
	}
	if len(ups) == 0 {
		return "", ""
	}
	var b strings.Builder
	for _, u := range ups {
		fmt.Fprintf(&b, "server=%s\n", u)
	}
	return "no-resolv\nstrict-order\n", b.String()
}

// artifactsFor returns filename -> content for one node, by role (§6.4).
func artifactsFor(cfg *config.Config, n *config.Node, target RenderTarget) (map[string]string, error) {
	switch n.Role {
	case "gateway":
		return gatewayArtifacts(cfg, n, target), nil
	case "edge":
		return edgeArtifacts(cfg, n), nil
	case "mesh_backbone":
		return mbnArtifacts(cfg, n), nil
	case "controller":
		return controllerArtifacts(cfg, n), nil
	default:
		return nil, fmt.Errorf("node %s: unknown role %q", n.ID, n.Role)
	}
}

func gatewayArtifacts(cfg *config.Config, n *config.Node, target RenderTarget) map[string]string {
	ifaces := n.Interfaces
	wan, lan, mesh, mgmt := ifaces["wan"], ifaces["lan"], ifaces["mesh"], ifaces["mgmt"]
	wlan := ifaces["wlan"] // optional Wi-Fi client interface (Phase 1, ADR-012)
	h := header(n.ID, "gateway")
	lanIP, lanMask, lanPrefix, _ := firstHost(cfg.Network.ClientPool)
	meshIP, meshMask, meshPrefix, _ := firstHost(cfg.Network.MeshSubnet)
	mgmtIP, mgmtMask, mgmtPrefix, _ := firstHost(cfg.Network.MgmtSubnet)
	planeIP := servicePlaneIP(cfg)

	// --- nftables (default-deny, §7.3) ---
	wlanForward, wlanMasq := "", ""
	if wlan != "" {
		wlanForward = "    iifname \"" + mesh + "\" oifname \"" + wlan + "\" accept\n" +
			"    iifname \"" + lan + "\" oifname \"" + wlan + "\" accept\n"
		wlanMasq = "    oifname \"" + wlan + "\" masquerade\n"
	}
	nft := h + substitute(tmplNFTGateway, map[string]string{
		"WAN": wan, "LAN": lan, "MESH": mesh, "MGMT": mgmt,
		"WLAN_FORWARD": wlanForward, "WLAN_MASQ": wlanMasq,
	})

	// --- split DNS drop-in (same template as the edge node) ---
	// Deployment-wide content with a shared header: identical bytes on
	// every node, so gateway and edge map to one destination safely.
	directives, servers := upstreamBlock(cfg)
	splitDNS := sharedHeader("split-dns") + substitute(tmplSplitDNS, map[string]string{
		"LOCAL_DOMAIN":        cfg.Network.DNS.LocalDomain,
		"SERVICE_SUBNET":      cfg.Network.ServiceSubnet,
		"SERVICE_PLANE_IP":    planeIP,
		"SERVICE_ADDRESSES":   dnsAddressBlock(cfg),
		"UPSTREAM_DIRECTIVES": directives,
		"UPSTREAM_SERVERS":    servers,
	})

	// --- policy routing (§14.3) ---
	policy := h + "# Policy routing (§14.3). mark -> table; default P1 (health-checked).\n" +
		"10.20.0.0/16 -> table mesh\n" +
		"mark 0x1 (P1 depin)    -> table depin\n" +
		"mark 0x2 (P2 tvws)     -> table tvws\n" +
		"mark 0x3 (P3 cellular) -> table cell\n" +
		"mark 0x4 (P4 lora)     -> table lora\n" +
		"default: P1 (health-checked)\n" +
		"interfaces: wan=" + wan + " lan=" + lan + " mesh=" + mesh + " mgmt=" + mgmt + "\n"
	if wlan != "" {
		policy += "wifi-client: " + wlan + " (P1-class optimizer uplink, Phase 2 — ADR-012;\n" +
			"  selected by the optimizer, routed via table depin while attached)\n"
	}

	probe := h + "# NOTE (Phase 1): the prober daemon loop lands in Phase 2; this unit\n# is installed but must NOT be enabled yet.\n[Unit]\nDescription=NGP-FI uplink health prober\nAfter=network-online.target\n\n[Service]\nType=simple\nExecStart=/usr/local/bin/ngpfi uplink status --daemon\nRestart=always\nRestartSec=5\n\n[Install]\nWantedBy=multi-user.target\n"
	dtn := h + "# NOTE (Phase 1): the DTN queue daemon lands in Phase 4; this unit\n# is a placeholder and must not be enabled yet.\n[Unit]\nDescription=NGP-FI DTN bundle queue (Bundle Protocol v7)\nAfter=network-online.target\n\n[Service]\nType=simple\nExecStart=/usr/local/bin/ngpfi dtn queue --daemon\nRestart=always\nRestartSec=5\n\n[Install]\nWantedBy=multi-user.target\n"
	deadmesh := h + "# deadmesh SOCKS5 bridge — installed but INACTIVE until P4 (§6.7).\n# Activation is driven by the failover daemon; never the default path\n# while P1–P3 are healthy.\n# NOTE (Phase 1): the daemon entrypoint and SOCKS5 bridge land in Phase 4;\n# this unit is a placeholder and must not be enabled yet.\n[Unit]\nDescription=NGP-FI deadmesh SOCKS5 bridge (standby)\nAfter=network-online.target\n\n[Service]\nType=simple\nExecStart=/usr/local/bin/ngpfi uplink failover p4 --activate-deadmesh\nRestart=always\nRestartSec=5\n\n[Install]\nWantedBy=multi-user.target\n"
	prom := h + "# Prometheus scrape config (gateway node).\nscrape_configs:\n  - job_name: ngpfi-gateway\n    static_configs:\n      - targets: ['localhost:9100']\n    metrics_path: /metrics\n"
	uciDefaults := "#!/bin/sh\n" + h + "# UCI defaults script (OpenWrt first-boot convention): imports the\n# NGP-FI network bundle once, then deletes itself.\n# Installed by `ngpfi apply` to /etc/uci-defaults/50-ngpfi.\nuci import network < /etc/ngpfi/uci/network\nuci commit network\n"
	imageNotes := h + "# OpenWrt x86 gateway image (Phase 1).\n# Build with the OpenWrt Image Builder — see\n# layers/l2-router/openwrt-x86/README.md for the full recipe. Summary:\n#   1. Download the x86_64 Image Builder for the target OpenWrt release.\n#   2. Verify its checksum against the release checksums file.\n#   3. make image PROFILE=generic PACKAGES=\"nftables dnsmasq ip-full curl ca-bundle kmod-mac80211 wpa-supplicant\"\n#   4. Flash the resulting combined-ext4 image (dd) and boot it.\n#   5. Run installers/install-gateway.sh --config <config> on first boot.\n# The UCI bundle this render emits (openwrt-uci/network) is applied by\n# /etc/uci-defaults/50-ngpfi at first boot; no image rebuild is needed to\n# change the network config afterwards — re-render and re-apply.\n"

	out := map[string]string{
		"nftables.rules":        nft,
		"split-dns.conf":        splitDNS,
		"policy-routing.conf":   policy,
		"health-probe.service":  probe,
		"dtn-queue.service":     dtn,
		"deadmesh.service":      deadmesh,
		"prometheus.yml":        prom,
		"uci-defaults/50-ngpfi": uciDefaults,
		"openwrt-image/README":  imageNotes,
		"jurisdiction-note.txt": h + "Startup reminder (§7.5): verify jurisdiction rules before serving\nthird parties — resale authorization, TVWS database allocation, CBRS/SAS\nregistration, and co-op structure. See docs/legal-compliance.md.\n",
	}

	switch target {
	case TargetOPNsense:
		// The XML declaration must be byte 0; the NGP-FI header is an XML
		// comment after it. The template keeps its own declaration so the
		// file is valid standalone; render strips it here.
		body := substitute(tmplOPNsense, map[string]string{
			"WAN": wan, "LAN": lan, "MESH": mesh, "MGMT": mgmt,
			"LAN_IP": lanIP, "LAN_PREFIX": strconv.Itoa(lanPrefix),
			"MESH_IP": meshIP, "MESH_PREFIX": strconv.Itoa(meshPrefix),
			"MGMT_IP": mgmtIP, "MGMT_PREFIX": strconv.Itoa(mgmtPrefix),
			"LOCAL_DOMAIN": cfg.Network.DNS.LocalDomain, "SERVICE_PLANE_IP": planeIP,
		})
		body = strings.TrimPrefix(body, "<?xml version=\"1.0\"?>\n")
		out["opnsense/config.xml"] = "<?xml version=\"1.0\"?>\n" +
			"<!-- NGP-FI generated artifact — DO NOT EDIT BY HAND\n" +
			"     node: " + n.ID + "\n     artifact: gateway\n" +
			"     Regenerate with: ngpfi render <config> -->\n" + body
	default: // openwrt
		wlanNetwork := ""
		if wlan != "" {
			wlanNetwork = "\nconfig interface 'wlan'\n" +
				"\toption ifname '" + wlan + "'\n" +
				"\toption proto 'dhcp'\n"
		}
		out["openwrt-uci/network"] = h + substitute(tmplNetworkUCI, map[string]string{
			"WAN": wan, "LAN": lan, "MESH": mesh, "MGMT": mgmt,
			"LAN_IP": lanIP, "LAN_NETMASK": lanMask,
			"MESH_IP": meshIP, "MESH_NETMASK": meshMask,
			"MGMT_IP": mgmtIP, "MGMT_NETMASK": mgmtMask,
			"WLAN_NETWORK": wlanNetwork,
		})
		if wlan != "" {
			out["openwrt-uci/wireless"] = h + tmplWirelessUCI
			out["wpa_supplicant-wlan.conf"] = h + tmplWPASupplicant
			uciDefaults += "uci import wireless < /etc/ngpfi/uci/wireless\nuci commit wireless\n"
			out["uci-defaults/50-ngpfi"] = uciDefaults
		}
	}
	return out
}

func edgeArtifacts(cfg *config.Config, n *config.Node) map[string]string {
	h := header(n.ID, "edge")
	directives, servers := upstreamBlock(cfg)
	addrBlock := dnsAddressBlock(cfg)
	hostapd := h + substitute(tmplHostapd, map[string]string{"NODE_ID": n.ID})
	dnsmasq := h + substitute(tmplDnsmasq, map[string]string{
		"CLIENT_POOL":         cfg.Network.ClientPool,
		"LOCAL_DOMAIN":        cfg.Network.DNS.LocalDomain,
		"SERVICE_PLANE_IP":    servicePlaneIP(cfg),
		"SERVICE_ADDRESSES":   addrBlock,
		"UPSTREAM_DIRECTIVES": directives,
		"UPSTREAM_SERVERS":    servers,
	})
	splitDNS := sharedHeader("split-dns") + substitute(tmplSplitDNS, map[string]string{
		"LOCAL_DOMAIN":        cfg.Network.DNS.LocalDomain,
		"SERVICE_SUBNET":      cfg.Network.ServiceSubnet,
		"SERVICE_PLANE_IP":    servicePlaneIP(cfg),
		"SERVICE_ADDRESSES":   addrBlock,
		"UPSTREAM_DIRECTIVES": directives,
		"UPSTREAM_SERVERS":    servers,
	})
	nft := h + tmplNFTEdge
	services := append([]string{}, n.Services...)
	sort.Strings(services)
	svcList := ""
	for _, s := range services {
		svcList += "  - " + s + "\n"
	}
	profile := h + substitute(tmplVirtualAPProfile, map[string]string{
		"NODE_ID": n.ID, "HARDWARE": n.Hardware, "SERVICES": svcList,
	})

	out := map[string]string{
		"hostapd.conf":      hostapd,
		"dnsmasq.conf":      dnsmasq,
		"nftables.rules":    nft,
		"split-dns.conf":    splitDNS,
		"virtualap.profile": profile,
	}
	out["docker-compose.yml"] = h + combinedCompose(cfg, n)
	for _, svc := range services {
		switch svc {
		case "homedroid":
			out["services/homedroid/docker-compose.yml"] = h + substitute(tmplHomedroid, map[string]string{
				"SERVICE_SUBNET": cfg.Network.ServiceSubnet,
				"LOCAL_DOMAIN":   cfg.Network.DNS.LocalDomain,
				"JELLYFIN_IP":    mustServiceIP(cfg, 11),
				"IMMICH_IP":      mustServiceIP(cfg, 12),
				"SYNCTHING_IP":   mustServiceIP(cfg, 13),
			})
		case "podroid":
			out["services/podroid/docker-compose.yml"] = h + substitute(tmplPodroid, map[string]string{
				"SERVICE_SUBNET": cfg.Network.ServiceSubnet,
				"LOCAL_DOMAIN":   cfg.Network.DNS.LocalDomain,
				"ADGUARD_IP":     mustServiceIP(cfg, 21),
				"UPTIME_KUMA_IP": mustServiceIP(cfg, 22),
				"VAULTWARDEN_IP": mustServiceIP(cfg, 23),
			})
		case "termux":
			out["services/termux/proot-profile.sh"] = h + substitute(tmplTermux, map[string]string{
				"SERVICE_SUBNET": cfg.Network.ServiceSubnet,
				"LOCAL_DOMAIN":   cfg.Network.DNS.LocalDomain,
				"TERMUX_IP":      mustServiceIP(cfg, 31),
			})
		}
	}
	return out
}

func mustServiceIP(cfg *config.Config, offset int) string {
	ip, err := serviceIP(cfg.Network.ServiceSubnet, offset)
	if err != nil {
		return "10.20.20.0"
	}
	return ip
}

// combinedCompose aggregates every configured service's apps into one
// compose file for the edge node (per-service files under services/ are
// authoritative; this file is the convenience aggregation).
func combinedCompose(cfg *config.Config, n *config.Node) string {
	var b strings.Builder
	b.WriteString("# Service plane (Phase 1): combined compose for Homedroid/Podroid.\n")
	b.WriteString("# Per-service files under services/ are authoritative.\n")
	b.WriteString("services:\n")
	services := append([]string{}, n.Services...)
	sort.Strings(services)
	any := false
	for _, svc := range services {
		for _, app := range serviceApps[svc] {
			ip, err := serviceIP(cfg.Network.ServiceSubnet, app.Offset)
			if err != nil {
				continue
			}
			any = true
			fmt.Fprintf(&b, "  %s:\n    image: %s\n    restart: unless-stopped\n    networks:\n      service-plane:\n        ipv4_address: %s\n", app.Name, app.Image, ip)
		}
	}
	if !any {
		b.WriteString("  # (no services configured for this node)\n")
	}
	fmt.Fprintf(&b, "networks:\n  service-plane:\n    name: ngpfi-service-plane\n    driver: bridge\n    ipam:\n      config:\n        - subnet: %s\n", cfg.Network.ServiceSubnet)
	return b.String()
}

func mbnArtifacts(cfg *config.Config, n *config.Node) map[string]string {
	h := header(n.ID, "mesh_backbone")
	batman := h + "# BATMAN-adv Layer-2 mesh (HaLow radio).\n# interface: halow0 (802.11ah), mesh subnet " + cfg.Network.MeshSubnet + "\nbatman-adv:\n  interface: halow0\n  mesh_subnet: " + cfg.Network.MeshSubnet + "\n  gateway_mode: server\n"
	halow := h + "# HaLow radio parameters (Morse Micro 802.11ah HAT).\nradio: halow\nband: sub-ghz\nbandwidth: 4MHz\ntxpower: 20dBm\n"
	meshtastic := h + "# Meshtastic channel config (LoRa).\n# Long-range fallback under the Reticulum overlay (§7.2).\nchannel: ngpfi-mesh\npsk: <see /var/lib/ngpfi/secrets/meshtastic.psk>\nregion: US\n"
	reticulum := h + "# Reticulum transport config.\n# Identity lives at " + cfg.Security.Reticulum.IdentityPath + " (0600, never logged).\n[reticulum]\ntransport_enabled = true\ninterfaces = lora, halow\n"
	gate := h + "# Gate-node advertisement: this MBN advertises Internet reachability\n# to the mesh when it has an uplink. (Phase 3: BATMAN-adv gateway mode.)\ngate_advertise: true\n"
	return map[string]string{
		"batman-adv.conf":         batman,
		"halow.conf":              halow,
		"meshtastic-channel.yaml": meshtastic,
		"reticulum.conf":          reticulum,
		"gate-advertisement.conf": gate,
	}
}

func controllerArtifacts(cfg *config.Config, n *config.Node) map[string]string {
	h := header(n.ID, "controller")
	var inv strings.Builder
	inv.WriteString("{\n  \"nodes\": [\n")
	for i, node := range cfg.Nodes {
		comma := ","
		if i == len(cfg.Nodes)-1 {
			comma = ""
		}
		fmt.Fprintf(&inv, "    {\"id\": %q, \"role\": %q, \"hardware\": %q}%s\n", node.ID, node.Role, node.Hardware, comma)
	}
	inv.WriteString("  ]\n}\n")
	playbook := h + "# Controller playbook (Ansible-style, Phase 5).\n# Applies the rendered artifacts to each node in inventory order.\n- hosts: all\n  tasks:\n    - name: render node artifacts\n      command: ngpfi render {{ config }}\n    - name: apply node artifacts\n      command: ngpfi apply {{ config }}\n"
	dashboard := h + "{\n  \"title\": \"NGP-FI uplink state\",\n  \"panels\": [\n    {\"title\": \"Active uplink tier\", \"type\": \"stat\"},\n    {\"title\": \"Per-tier probe health\", \"type\": \"timeseries\"},\n    {\"title\": \"DTN queue depth\", \"type\": \"timeseries\"}\n  ]\n}\n"
	alerts := h + "# Alert rules (Phase 5): gateway loss, uplink tier down, DTN backlog.\n- alert: GatewayDown\n  expr: up{job=\"ngpfi-gateway\"} == 0\n  for: 1m\n- alert: UplinkTierDown\n  expr: ngpfi_uplink_healthy == 0\n  for: 90s\n- alert: DTNBacklogHigh\n  expr: ngpfi_dtn_queue_depth > 100\n  for: 5m\n"
	return map[string]string{
		"inventory.json":         inv.String(),
		"playbook.yml":           playbook,
		"grafana-dashboard.json": dashboard,
		"alert-rules.yml":        alerts,
	}
}
