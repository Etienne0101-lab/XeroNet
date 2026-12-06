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
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"ngpfi/cli/internal/config"
	"ngpfi/cli/internal/controller"
	"ngpfi/cli/internal/overlay"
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

//go:embed templates/grafana/ngpfi-uplink.json
var tmplGrafanaUplink string

//go:embed templates/grafana/ngpfi-dtn-deadmesh.json
var tmplGrafanaDTN string

//go:embed templates/layers/l2-router/gateway-ha/keepalived.conf.tmpl
var tmplKeepalived string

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
	// VRRP (protocol 112, multicast 224.0.0.18) is allowed on the mesh
	// interface only when the deployment has two gateways (ADR-025) —
	// a single gateway has no election to run, and the rule would be
	// dead config.
	vrrpRule := ""
	if gatewayCount(cfg) >= 2 {
		vrrpRule = "    iifname \"" + mesh + "\" ip protocol 112 accept # VRRP (keepalived, HA pair)\n"
	}
	wlanForward, wlanMasq := "", ""
	if wlan != "" {
		wlanForward = "    iifname \"" + mesh + "\" oifname \"" + wlan + "\" accept\n" +
			"    iifname \"" + lan + "\" oifname \"" + wlan + "\" accept\n"
		wlanMasq = "    oifname \"" + wlan + "\" masquerade\n"
	}
	nft := h + substitute(tmplNFTGateway, map[string]string{
		"WAN": wan, "LAN": lan, "MESH": mesh, "MGMT": mgmt,
		"WLAN_FORWARD": wlanForward, "WLAN_MASQ": wlanMasq,
		"VRRP_RULE": vrrpRule,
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
		policy += "wifi-client: " + wlan + " (P1-class optimizer uplink, ADR-012 decided;\n" +
			"  selected by the optimizer, routed via table depin while attached;\n" +
			"  the daemon re-points the P1 route at wlan0 when Wi-Fi wins P1)\n"
	}

	probe := h + "# Uplink health-probe daemon (Phase 2, ADR-013): probes every\n# tier every 30 s (ICMP x2 + HTTP 204 + DNS), drives the failover\n# state machine, the optimizer, and policy routing. Installed by\n# `ngpfi apply`; the installer does NOT enable it (ADR-010) — enable\n# with: systemctl enable --now ngpfi-health-probe.service\n[Unit]\nDescription=NGP-FI uplink health prober\nAfter=network-online.target\n\n[Service]\nType=simple\nExecStart=/usr/local/bin/ngpfi daemon\nRestart=always\nRestartSec=5\n\n[Install]\nWantedBy=multi-user.target\n"
	dtn := h + "# DTN queue service (Phase 4): runs `ngpfi dtn serve`, the\n# standalone flush scheduler. Installed but must not be enabled yet —\n# enable by hand once the gateway is provisioned (ADR-010).\n[Unit]\nDescription=NGP-FI DTN bundle queue (Bundle Protocol v7)\nAfter=network-online.target\n\n[Service]\nType=simple\nExecStart=/usr/local/bin/ngpfi dtn serve\nRestart=always\nRestartSec=5\n\n[Install]\nWantedBy=multi-user.target\n"
	deadmesh := h + "# deadmesh SOCKS5 bridge — installed but INACTIVE until P4 (§6.7).\n# Activation is driven by the failover daemon; never the default path\n# while P1–P3 are healthy.\n# NOTE (Phase 4): the bridge is real now, but this unit must not be enabled yet —\n# the failover daemon manages activation on dtn-enabled (ADR-021).\n[Unit]\nDescription=NGP-FI deadmesh SOCKS5 bridge (standby)\nAfter=network-online.target\n\n[Service]\nType=simple\nExecStart=/usr/local/bin/ngpfi uplink failover p4 --activate-deadmesh\nRestart=always\nRestartSec=5\n\n[Install]\nWantedBy=multi-user.target\n"
	// Prometheus scrape config (gateway node, ADR-028): the controller
	// scrapes every gateway over the MGMT VLAN at <mgmt-ip>:9100, so
	// the targets are the mgmt IPs of all gateways in the deployment
	// (controller.MgmtIP: 1 + config index into the mgmt subnet) —
	// not localhost. A single-gateway deployment still lists its own
	// mgmt IP, so the same file works for both shapes.
	gwTargets := []string{}
	for _, gn := range cfg.Nodes {
		if gn.Role == "gateway" {
			if ip := controller.MgmtIP(cfg, gn); ip != "" {
				gwTargets = append(gwTargets, "'"+ip+":9100'")
			}
		}
	}
	prom := h + "# Prometheus scrape config (gateway node, ADR-028).\\n" +
		"# The controller (Prometheus, job ngpfi-gateway) scrapes these\\n" +
		"# targets over the MGMT VLAN; localhost is NOT scraped, so a\\n" +
		"# gateway that loses its MGMT link is visible as down.\\n" +
		"scrape_configs:\\n  - job_name: ngpfi-gateway\\n    static_configs:\\n      - targets: [" + strings.Join(gwTargets, ", ") + "]\\n    metrics_path: /metrics\\n"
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

	// --- L5 overlay (Phase 3, ADR-015) — one artifact set per the
	// deployment's wireguard_overlay choice; no key material rendered. ---
	switch cfg.Security.WireguardOverlay {
	case "raw":
		// Overlay /32s are carved from the top of the mesh /16
		// (10.20.0.200/24); node mesh IPs live at .1-.10, so the
		// overlay range never collides with them.
		ovIP, err := serviceIP(cfg.Network.MeshSubnet, 200+nodeIndex(n.ID))
		if err != nil {
			ovIP = "10.20.0.201"
		}
		out["overlay/wg0.conf"] = h + overlay.WireGuardConfig(n.ID, ovIP, nil) +
			"# Peers: add one [Peer] block per remote node with its PUBLIC key\n" +
			"# (public keys are not secrets; exchange them out of band). The\n" +
			"# installer validates this file with the overlay package; the\n" +
			"# private key is substituted from /var/lib/ngpfi/secrets/wg0.key.\n"
	case "tailscale":
		out["overlay/tailscale-up.sh"] = h + overlay.TailscaleUpScript(n.ID, "/var/lib/ngpfi/secrets/tailscale.authkey", cfg.Network.MeshSubnet)
	case "zerotier":
		out["overlay/zerotier-join.sh"] = h + overlay.ZeroTierJoinScript(n.ID)
	case "none", "":
		// No overlay configured for this deployment.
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
	// --- keepalived / VRRP (Phase 5, ADR-025) — HA pairs only: the
	// deployment has ≥2 gateways. The config is the real one: it runs
	// unchanged under keepalived on the gateway (same file the
	// ha-promotion sim validates with keepalived -t). No auth_pass
	// (ADR-016): VRRP auth is plaintext-equivalent, access control
	// lives in the nftables VRRP rule above. The unit is installed,
	// never enabled (ADR-010).
	if gatewayCount(cfg) >= 2 {
		inv := controller.BuildInventory(cfg)
		var ha *controller.HAPeer
		for _, in := range inv.Nodes {
			if in.ID == n.ID {
				ha = in.HAPeer
			}
		}
		if ha != nil {
			out["keepalived.conf"] = substitute(tmplKeepalived, map[string]string{
				"NODE_ID": n.ID, "STATE": ha.State,
				"PRIORITY": strconv.Itoa(ha.Priority),
				"VIRTUAL_IP": "10.20.0.1", "VIRTUAL_ROUTER_ID": "51",
				"ADVERT_INT": "1", "INTERFACE": mesh,
			})
			out["keepalived.service"] = h + "# keepalived VRRP (Phase 5, ADR-025): holds the floating\\n# virtual IP 10.20.0.1 for the gateway HA pair. Installed but\\n# must not be enabled yet — enable by hand on a two-gateway\\n# deployment once keepalived is installed (ADR-010).\\n[Unit]\\nDescription=NGP-FI VRRP gateway HA (keepalived)\\nAfter=network-online.target\\n\\n[Service]\\nType=simple\\nExecStart=/usr/sbin/keepalived -f /etc/keepalived/keepalived.conf -D\\nRestart=always\\nRestartSec=5\\n\\n[Install]\\nWantedBy=multi-user.target\\n"
		}
	}

	return out
}

// gatewayCount counts the gateway nodes in a config.
func gatewayCount(cfg *config.Config) int {
	n := 0
	for _, node := range cfg.Nodes {
		if node.Role == "gateway" {
			n++
		}
	}
	return n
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
	// Mesh IP: base + 1 + node index (mbn-01 -> .2, mbn-02 -> .3).
	// The gateway holds .1 (firstHost); .200+ is the WireGuard overlay
	// range, so MBN mesh IPs never collide with either.
	idx := nodeIndex(n.ID)
	meshIP, err := serviceIP(cfg.Network.MeshSubnet, 1+idx)
	if err != nil {
		meshIP = "10.20.0.2"
	}
	meshCIDR := meshIP + "/16"
	identityPath := cfg.Security.Reticulum.IdentityPath
	if identityPath == "" {
		identityPath = "/var/lib/ngpfi/reticulum"
	}
	hasUplink := len(n.Uplinks) > 0
	gwMode := "off"
	gate := "false"
	uplinks := "[]"
	if hasUplink {
		gwMode = "server"
		gate = "true"
		uplinks = "[" + strings.Join(n.Uplinks, ", ") + "]"
	}

	// --- BATMAN-adv (real batctl command set; there is no batctl config
	// file — the mesh-up.sh script executes these lines, and the adapter
	// test validates each line against batctl's command grammar) ---
	batman := h + "# BATMAN-adv Layer-2 mesh over the HaLow radio (halow0).\n" +
		"# There is no batctl config file: BATMAN-adv is driven by batctl\n" +
		"# commands and sysfs. This file IS that command set; mesh-up.sh\n" +
		"# executes it (operator step — the installer never activates it,\n" +
		"# ADR-010). Interface config: /sys/class/net/bat0/ (see below).\n" +
		"#\n" +
		"# sysfs equivalents (what the commands below set):\n" +
		"#   /sys/class/net/bat0/mesh/gw_mode         = " + gwMode + "\n" +
		"#   /sys/class/net/bat0/mesh/orig_interval   = 1000\n" +
		"#   /sys/class/net/bat0/mesh/hop_penalty     = 30\n" +
		"#   /sys/class/net/bat0/mesh/gw_sel_class    = 20\n" +
		"batctl if add halow0\n" +
		"batctl gw_mode " + gwMode + "\n" +
		"batctl orig_interval 1000\n" +
		"batctl hop_penalty 30\n" +
		"batctl gw_sel_class 20\n" +
		"batctl multicast_mode 1\n"

	// --- HaLow radio (Morse Micro 802.11ah HAT): `iw` mesh-point bring-up ---
	halow := h + "# HaLow radio parameters (Morse Micro 802.11ah HAT, interface halow0).\n" +
		"# Bring-up is standard `iw` mesh-point commands (executed by mesh-up.sh):\n" +
		"#   iw dev halow0 set type mp\n" +
		"#   iw dev halow0 mesh join ngpfi-mesh\n" +
		"#   ip link set halow0 up\n" +
		"#   ip addr add " + meshCIDR + " dev halow0\n" +
		"interface: halow0\n" +
		"mode: mesh-point\n" +
		"mesh_id: ngpfi-mesh\n" +
		"frequency_mhz: 915\n" +
		"bandwidth_mhz: 4\n" +
		"txpower_dbm: 20\n" +
		"mesh_ip: " + meshCIDR + "\n"

	// --- Meshtastic channel config (real export format; the adapter test
	// builds real ChannelSettings + LoRaConfig protobufs from it) ---
	meshtastic := h + "# Meshtastic channel config (LoRa, /dev/ttyUSB0).\n" +
		"# Real Meshtastic export shape (channel_settings + lora_config).\n" +
		"# The PSK is NEVER rendered: it lives in\n" +
		"# /var/lib/ngpfi/secrets/meshtastic.psk (base64, 0600) and the\n" +
		"# installer substitutes it at install time. Apply with the\n" +
		"# meshtastic CLI once the PSK is in place (see\n" +
		"# layers/l1-mesh/lora/README.md).\n" +
		"channel_settings:\n" +
		"  channel_num: 0\n" +
		"  name: ngpfi-mesh\n" +
		"  psk: <see /var/lib/ngpfi/secrets/meshtastic.psk>\n" +
		"  uplink_enabled: false\n" +
		"  downlink_enabled: false\n" +
		"lora_config:\n" +
		"  use_preset: true\n" +
		"  modem_preset: LONG_FAST\n" +
		"  region: US\n" +
		"  hop_limit: 3\n" +
		"  tx_power: 20\n" +
		"  channel_num: 0\n" +
		"device: /dev/ttyUSB0\n"

	// --- Reticulum transport config (REAL Reticulum config file,
	// configobj format — the same file rnsd reads; the adapter test
	// parses it with RNS's own config parser). Two transports:
	// LoRa via PipeInterface to the serial bridge, and the BATMAN-adv
	// mesh itself via UDPInterface on bat0 (Reticulum rides the mesh
	// as an IP transport). Identity: the node identity file (0600,
	// generated by install-mbn.sh via rnid, never logged). ---
	reticulum := h + "# Reticulum transport config — node " + n.ID + "\n" +
		"# Real Reticulum config file (configobj format). Read by rnsd\n" +
		"# (--config /etc/reticulum) and by any RNS program. The LoRa\n" +
		"# transport is a PipeInterface to the serial bridge\n" +
		"# (/usr/local/bin/ngpfi-lora-bridge, installed by install-mbn.sh);\n" +
		"# in the sim the test substitutes the hub endpoint command for\n" +
		"# that line — a config change only (ADR-005 adapter test).\n" +
		"# Identity: " + identityPath + " (0600, never logged).\n" +
		"[reticulum]\n" +
		"enable_transport = yes\n" +
		"share_instance = yes\n" +
		"instance_name = " + n.ID + "\n" +
		"\n" +
		"[logging]\n" +
		"loglevel = 4\n" +
		"\n" +
		"[interfaces]\n" +
		"  [[LoRa Pipe Interface]]\n" +
		"    type = PipeInterface\n" +
		"    enabled = yes\n" +
		"    command = /usr/local/bin/ngpfi-lora-bridge --device /dev/ttyUSB0 --baud 115200\n" +
		"\n" +
		"  [[Mesh UDP Interface]]\n" +
		"    type = UDPInterface\n" +
		"    enabled = yes\n" +
		"    device = bat0\n" +
		"    port = 4242\n"

	// --- Gate-node advertisement (BATMAN-adv gw_mode; ADR-014): any MBN
	// with an uplink advertises Internet reachability to the mesh. ---
	gateConf := h + "# Gate-node advertisement: this MBN " +
		map[bool]string{true: "HAS", false: "has NO"}[hasUplink] + " an uplink" +
		map[bool]string{true: " (" + strings.Join(n.Uplinks, ", ") + ")", false: ""}[hasUplink] + ",\n" +
		"# so it " + map[bool]string{true: "ADVERTISES", false: "does NOT advertise"}[hasUplink] +
		" Internet reachability to the mesh (batctl gw_mode " + gwMode + ").\n" +
		"gate_advertise: " + gate + "\n" +
		"uplinks: " + uplinks + "\n" +
		"batman_gw_mode: " + gwMode + "\n"

	// --- Mesh bring-up script (operator step; installer never runs it) ---
	meshUp := "#!/bin/sh\n" + h + "# Mesh bring-up — node " + n.ID + " (OPERATOR STEP).\n" +
		"# The installer installs this script and validates it; it NEVER runs it (ADR-010).\n" +
		"# Run by hand after provisioning: sh /etc/ngpfi/" + n.ID + "/mesh-up.sh\n" +
		"#   1. HaLow interface up + mesh join (halow.conf)\n" +
		"#   2. BATMAN-adv: batctl if add halow0 + gw_mode (batman-adv.conf)\n" +
		"#   3. Reticulum: rnsd --config /etc/reticulum (identity already generated)\n" +
		"set -eu\n" +
		"command -v iw >/dev/null 2>&1 || { echo \"iw not found (HaLow HAT tooling missing)\" >&2; exit 1; }\n" +
		"command -v batctl >/dev/null 2>&1 || { echo \"batctl not found (BATMAN-adv tooling missing)\" >&2; exit 1; }\n" +
		"iw dev halow0 set type mp\n" +
		"iw dev halow0 mesh join ngpfi-mesh\n" +
		"ip link set halow0 up\n" +
		"ip addr add " + meshCIDR + " dev halow0\n" +
		"batctl if add halow0\n" +
		"batctl gw_mode " + gwMode + "\n" +
		"batctl orig_interval 1000\n" +
		"batctl hop_penalty 30\n" +
		"batctl gw_sel_class 20\n" +
		"batctl multicast_mode 1\n" +
		"echo \"mesh up: " + n.ID + " on halow0 (" + meshCIDR + "), BATMAN-adv gw_mode " + gwMode + "\"\n"

	// --- Reticulum systemd unit (installed, NOT enabled — ADR-010) ---
	rnsdUnit := h + "# Reticulum transport daemon (rnsd). Installed but NOT enabled\n" +
		"# (ADR-010): enable with `systemctl enable --now ngpfi-reticulum.service`\n" +
		"# once the identity is generated and the config is in /etc/reticulum.\n" +
		"# The ExecStart path is rewritten by install-mbn.sh when rnsd lives\n" +
		"# elsewhere (pip --user installs put it in ~/.local/bin/rnsd).\n" +
		"[Unit]\nDescription=NGP-FI Reticulum transport (rnsd)\nAfter=network-online.target\n\n[Service]\nType=simple\nExecStart=/usr/local/bin/rnsd --config /etc/reticulum\nRestart=always\nRestartSec=5\n\n[Install]\nWantedBy=multi-user.target\n"
	// --- L5 overlay (Phase 3, ADR-015) — MBNs join the same overlay as the
	// gateway; no key material rendered. Mirrors gatewayArtifacts: the
	// overlay kind comes from security.wireguard_overlay, and `ngpfi apply`
	// places the artifact under etc/ngpfi/<node-id>/overlay/. ---
	out := map[string]string{
		"batman-adv.conf":         batman,
		"halow.conf":              halow,
		"meshtastic-channel.yaml": meshtastic,
		"reticulum.conf":          reticulum,
		"gate-advertisement.conf": gateConf,
		"mesh-up.sh":              meshUp,
		"ngpfi-reticulum.service": rnsdUnit,
	}
	switch cfg.Security.WireguardOverlay {
	case "raw":
		// Overlay /32s are carved from the top of the mesh /16
		// (10.20.0.200/24); node mesh IPs live at .1-.10, so the
		// overlay range never collides with them.
		ovIP, err := serviceIP(cfg.Network.MeshSubnet, 200+idx)
		if err != nil {
			ovIP = "10.20.0.201"
		}
		out["overlay/wg0.conf"] = h + overlay.WireGuardConfig(n.ID, ovIP, nil) +
			"# Peers: add one [Peer] block per remote node with its PUBLIC key\n" +
			"# (public keys are not secrets; exchange them out of band). The\n" +
			"# installer validates this file with the overlay package; the\n" +
			"# private key is substituted from /var/lib/ngpfi/secrets/wg0.key.\n"
	case "tailscale":
		out["overlay/tailscale-up.sh"] = h + overlay.TailscaleUpScript(n.ID, "/var/lib/ngpfi/secrets/tailscale.authkey", cfg.Network.MeshSubnet)
	case "zerotier":
		out["overlay/zerotier-join.sh"] = h + overlay.ZeroTierJoinScript(n.ID)
	case "none", "":
		// No overlay configured for this deployment.
	}
	return out
}

// nodeIndex returns the numeric suffix of a node id (mbn-01 -> 1,
// gn-02 -> 2); 0 when there is none.
func nodeIndex(id string) int {
	i := len(id)
	for i > 0 && id[i-1] >= '0' && id[i-1] <= '9' {
		i--
	}
	if i == len(id) {
		return 0
	}
	n, err := strconv.Atoi(id[i:])
	if err != nil {
		return 0
	}
	return n
}

func controllerArtifacts(cfg *config.Config, n *config.Node) map[string]string {
	h := header(n.ID, "controller")

	// --- inventory.json (Phase 5, ADR-028): the real inventory from
	// the config — node ids, roles, hardware, per-node mgmt IPs and
	// the HA pair block when the deployment has two gateways. The
	// generated_from field names the config file it came from
	// (config.SourcePath, set by config.Load); GeneratedAt is the
	// render time — deterministic per render, and the render test
	// pins it as "a timestamp", not a fixed value.
	inv := controller.BuildInventory(cfg)
	invJSON, _ := json.MarshalIndent(inv, "", "  ")
	inventory := string(invJSON) + "\n"

	// --- playbook.yml: the real config filename (basename of the
	// loaded config path), not a placeholder. The playbook renders
	// and applies that config on every node in inventory order.
	cfgFile := cfg.SourcePath
	if base := filepath.Base(cfgFile); base != "" && base != "." {
		cfgFile = base
	}
	playbook := h + "# Controller playbook (Ansible-style, Phase 5).\n# Applies the rendered artifacts to each node in inventory order.\n# Config: " + cfgFile + " (the file this render was generated from).\n- hosts: all\n  tasks:\n    - name: render node artifacts\n      command: ngpfi render " + cfgFile + "\n    - name: apply node artifacts\n      command: ngpfi apply " + cfgFile + "\n"

	// --- Grafana dashboards (Phase 5, ADR-027/028): the real
	// dashboard JSONs, emitted verbatim (no substitution — the
	// $label legend syntax must survive the render) and WITHOUT the
	// `#` header comment: a `#` line would make the file invalid
	// JSON, and the dashboards must be importable as-is. Provenance
	// lives in each file's "description" field instead. Queries use
	// the frozen ngpfi_* metric names (uplink dashboard) and the
	// frozen dtn_* names (DTN dashboard); datasource UID ngpfi-prom
	// is provisioned by install-controller.sh.
	uplinkDashboard := tmplGrafanaUplink + "\n"
	dtnDashboard := tmplGrafanaDTN + "\n"

	// --- Alert rules (Phase 5, ADR-026): the same 8 rules the
	// in-daemon evaluator implements (same names, thresholds and
	// durations — the two evaluators must never disagree).
	// GatewayDown is Prometheus-only by nature: only Prometheus can
	// see a gateway that stopped scraping.
	alerts := h + `# Alert rules (Phase 5, ADR-026): the in-daemon evaluator
# (cli/internal/controller/alerts.go) implements the same rules with
# the same names, thresholds and durations. GatewayDown is
# Prometheus-only: only Prometheus can see a gateway that stopped
# scraping (the daemon cannot report its own absence).
groups:
- name: ngpfi
  rules:
  - alert: GatewayDown
    expr: up{job="ngpfi-gateway"} == 0
    for: 1m
    labels:
      severity: critical
    annotations:
      summary: "Gateway {{ $labels.instance }} is down (no scrape)"
  - alert: UplinkTierDown
    expr: ngpfi_uplink_healthy{tier="P1"} == 0
    for: 90s
    labels:
      severity: warning
    annotations:
      summary: "Tier P1 (DePIN/NYC Wi-Fi) unhealthy"
  - alert: AllUplinksDown
    expr: sum(ngpfi_uplink_healthy) == 0
    for: 90s
    labels:
      severity: critical
    annotations:
      summary: "No uplink tier healthy"
  - alert: DTNBacklogHigh
    expr: sum(dtn_queue_depth) > 100
    for: 5m
    labels:
      severity: warning
    annotations:
      summary: "DTN queue depth above 100"
  - alert: DTNOldestBundleStale
    expr: dtn_oldest_bundle_age_seconds > 3600
    for: 5m
    labels:
      severity: warning
    annotations:
      summary: "Oldest DTN bundle is over 1 hour old"
  - alert: DeadmeshActiveWhileUplinkUp
    expr: ngpfi_deadmesh_active == 1 and on(instance) (ngpfi_uplink_active{tier!="P4"} == 1)
    for: 5m
    labels:
      severity: critical
    annotations:
      summary: "Deadmesh bridge active while an uplink tier is up"
  - alert: HAPromotion
    expr: changes(ngpfi_ha_master[5m]) > 0
    for: 0s
    labels:
      severity: info
    annotations:
      summary: "VRRP master changed"
  - alert: OptimizerNoCandidates
    expr: ngpfi_optimizer_enabled == 1 and on(instance) (ngpfi_optimizer_candidates == 0)
    for: 10m
    labels:
      severity: warning
    annotations:
      summary: "Optimizer enabled but no Wi-Fi candidates found"
`

	// --- controller firewall (Phase 5, ADR-028): default-deny input;
	// Prometheus (9100/tcp) is reachable only from the MGMT subnet,
	// SSH only from MGMT. The daemon binds loopback by default, so
	// 9100/tcp on MGMT is the scrape path; loopback stays open for
	// local checks.
	nft := h + `# Default-deny firewall, controller node (§7.3, ADR-028).
# 9100/tcp (metrics + API + UI) is reachable only from the MGMT
# subnet — the controller scrapes gateways over MGMT, and the
# operator reaches the UI over MGMT or an SSH forward.
table inet ngpfi {
  chain input {
    type filter hook input priority 0; policy drop;
    iif "lo" accept
    ct state established,related accept
    ip saddr ` + cfg.Network.MgmtSubnet + ` tcp dport 9100 accept # metrics/API/UI (MGMT only)
    ip saddr ` + cfg.Network.MgmtSubnet + ` tcp dport 22 accept # mgmt SSH only
    log prefix "ngpfi-drop: " drop
  }
}
`

	return map[string]string{
		"inventory.json":                   inventory,
		"playbook.yml":                     playbook,
		"grafana/ngpfi-uplink.json":        uplinkDashboard,
		"grafana/ngpfi-dtn-deadmesh.json":  dtnDashboard,
		"alert-rules.yml":                  alerts,
		"nftables.rules":                   nft,
	}
}
