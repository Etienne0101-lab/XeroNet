// Package render turns a validated Config into per-node artifacts (§6.4).
// Output is deterministic: identical input produces byte-identical output —
// nodes are emitted in config order, maps are iterated in sorted key order,
// and no timestamps, random values, or absolute host paths are embedded.
// Secrets are never rendered: artifacts reference secret/env files by path
// only (§7.3).
package render

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"ngpfi/cli/internal/config"
)

// Render writes artifacts for every node in cfg to outDir/<node-id>/.
// It is idempotent: files whose content is unchanged are left untouched,
// and re-rendering produces no diff.
func Render(cfg *config.Config, outDir string) ([]string, error) {
	var written []string
	for _, n := range cfg.Nodes {
		dir := filepath.Join(outDir, n.ID)
		files, err := artifactsFor(cfg, &n)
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

func header(nodeID, artifact string) string {
	return "# NGP-FI generated artifact — DO NOT EDIT BY HAND\n" +
		"# node: " + nodeID + "\n# artifact: " + artifact + "\n" +
		"# Regenerate with: ngpfi render <config>\n"
}

// artifactsFor returns filename -> content for one node, by role (§6.4).
func artifactsFor(cfg *config.Config, n *config.Node) (map[string]string, error) {
	switch n.Role {
	case "gateway":
		return gatewayArtifacts(cfg, n), nil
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

func gatewayArtifacts(cfg *config.Config, n *config.Node) map[string]string {
	ifaces := n.Interfaces
	wan, lan, mesh, mgmt := ifaces["wan"], ifaces["lan"], ifaces["mesh"], ifaces["mgmt"]
	h := header(n.ID, "gateway")
	nft := h + `
# Default-deny firewall (§7.3). Inbound unsolicited traffic is dropped;
# only established/related traffic and explicit port forwards pass.
table inet ngpfi {
  chain input {
    type filter hook input priority 0; policy drop;
    iif "lo" accept
    ct state established,related accept
    iifname "` + mgmt + `" tcp dport 22 accept # mgmt SSH only
    log prefix "ngpfi-drop: " drop
  }
  chain forward {
    type filter hook forward priority 0; policy drop;
    ct state established,related accept
    iifname "` + mesh + `" oifname "` + wan + `" accept
    iifname "` + lan + `" oifname "` + wan + `" accept
  }
  chain postrouting {
    type nat hook postrouting priority 100; policy accept;
    oifname "` + wan + `" masquerade
  }
}
`
	policy := h + "# Policy routing (§14.3). mark -> table; default P1 (health-checked).\n" +
		"10.20.0.0/16 -> table mesh\n" +
		"mark 0x1 (P1 depin)    -> table depin\n" +
		"mark 0x2 (P2 tvws)     -> table tvws\n" +
		"mark 0x3 (P3 cellular) -> table cell\n" +
		"mark 0x4 (P4 lora)     -> table lora\n" +
		"default: P1 (health-checked)\n" +
		"interfaces: wan=" + wan + " lan=" + lan + " mesh=" + mesh + " mgmt=" + mgmt + "\n"
	probe := h + "# NOTE (Phase 0): the prober daemon loop lands in Phase 2; this unit\n# is a placeholder and must not be enabled yet.\n[Unit]\nDescription=NGP-FI uplink health prober\nAfter=network-online.target\n\n[Service]\nType=simple\nExecStart=/usr/local/bin/ngpfi uplink status --daemon\nRestart=always\nRestartSec=5\n\n[Install]\nWantedBy=multi-user.target\n"
	dtn := h + "# NOTE (Phase 0): the DTN queue daemon lands in Phase 4; this unit\n# is a placeholder and must not be enabled yet.\n[Unit]\nDescription=NGP-FI DTN bundle queue (Bundle Protocol v7)\nAfter=network-online.target\n\n[Service]\nType=simple\nExecStart=/usr/local/bin/ngpfi dtn queue --daemon\nRestart=always\nRestartSec=5\n\n[Install]\nWantedBy=multi-user.target\n"
	deadmesh := h + "# deadmesh SOCKS5 bridge — installed but INACTIVE until P4 (§6.7).\n# Activation is driven by the failover daemon; never the default path\n# while P1–P3 are healthy.\n# NOTE (Phase 0): the daemon entrypoint and SOCKS5 bridge land in Phase 4;\n# this unit is a placeholder and must not be enabled yet.\n[Unit]\nDescription=NGP-FI deadmesh SOCKS5 bridge (standby)\nAfter=network-online.target\n\n[Service]\nType=simple\nExecStart=/usr/local/bin/ngpfi uplink failover p4 --activate-deadmesh\nRestart=always\nRestartSec=5\n\n[Install]\nWantedBy=multi-user.target\n"
	prom := h + "# Prometheus scrape config (gateway node).\nscrape_configs:\n  - job_name: ngpfi-gateway\n    static_configs:\n      - targets: ['localhost:9100']\n    metrics_path: /metrics\n"
	uci := h + "# OpenWrt UCI bundle (primary gateway target, ADR-003).\n# Apply on the gateway with: ngpfi apply <config>\nconfig interface 'wan'\n\toption ifname '" + wan + "'\n\toption proto 'dhcp'\n\nconfig interface 'lan'\n\toption ifname '" + lan + "'\n\toption proto 'static'\n\toption ipaddr '10.20.10.1'\n\toption netmask '255.255.255.0'\n\nconfig interface 'mesh'\n\toption ifname '" + mesh + "'\n\toption proto 'static'\n\toption ipaddr '10.20.0.1'\n\toption netmask '255.255.0.0'\n\nconfig interface 'mgmt'\n\toption ifname '" + mgmt + "'\n\toption proto 'static'\n\toption ipaddr '10.20.99.1'\n\toption netmask '255.255.255.0'\n"
	return map[string]string{
		"openwrt-uci/network":   uci,
		"nftables.rules":        nft,
		"policy-routing.conf":   policy,
		"health-probe.service":  probe,
		"dtn-queue.service":     dtn,
		"deadmesh.service":      deadmesh,
		"prometheus.yml":        prom,
		"jurisdiction-note.txt": h + "Startup reminder (§7.5): verify jurisdiction rules before serving\nthird parties — resale authorization, TVWS database allocation, CBRS/SAS\nregistration, and co-op structure. See docs/legal-compliance.md.\n",
	}
}

func edgeArtifacts(cfg *config.Config, n *config.Node) map[string]string {
	h := header(n.ID, "edge")
	hostapd := h + "interface=wlan0\n" +
		"driver=nl80211\n" +
		"ssid=NGP-FI-" + n.ID + "\n" +
		"hw_mode=g\n" +
		"channel=6\n" +
		"wpa=2\n" +
		"# WPA passphrase is NOT rendered here; it lives in the node secret file.\n" +
		"# wpa_passphrase=<see /var/lib/ngpfi/secrets/wifi.passphrase>\n"
	dnsmasq := h + "# DHCP + split DNS (§6.5): *.mesh.local -> service plane.\n" +
		"interface=wlan0\n" +
		"dhcp-range=" + cfg.Network.ClientPool + "\n" +
		"address=/" + cfg.Network.DNS.LocalDomain + "/10.20.20.1\n" +
		"server=/" + cfg.Network.DNS.LocalDomain + "/10.20.20.1\n" +
		"server=8.8.8.8\n"
	nft := h + "# Default-deny firewall (edge node).\ntable inet ngpfi {\n  chain input {\n    type filter hook input priority 0; policy drop;\n    iif \"lo\" accept\n    ct state established,related accept\n  }\n}\n"
	compose := h + "# Service plane (Phase 1): compose file for Homedroid/Podroid services.\nservices:\n"
	services := append([]string{}, n.Services...)
	sort.Strings(services)
	for _, s := range services {
		compose += "  " + s + ":\n    image: ngpfi/" + s + ":latest\n    restart: unless-stopped\n"
	}
	if len(services) == 0 {
		compose += "  # (no services configured for this node)\n"
	}
	profile := h + "# VirtualAP profile (hostapd/dnsmasq/nftables, Phase 1).\nnode: " + n.ID + "\nrole: edge\nhardware: " + n.Hardware + "\n"
	return map[string]string{
		"hostapd.conf":       hostapd,
		"dnsmasq.conf":       dnsmasq,
		"nftables.rules":     nft,
		"split-dns.conf":     dnsmasq,
		"docker-compose.yml": compose,
		"virtualap.profile":  profile,
	}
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
