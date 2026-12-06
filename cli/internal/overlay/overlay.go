// Package overlay generates L5 overlay configs (Phase 3, ADR-015):
// raw WireGuard, Tailscale, and ZeroTier, plus the DTN hook contract
// the Phase 4 daemon will consume.
//
// Rules that shape every generator here:
//   - No key material is ever rendered. Private keys live in 0600 files
//     under the node state dir and are referenced by path (WireGuard) or
//     by secret file (Tailscale authkey, ZeroTier network id). A rendered
//     artifact that contains a real key is a bug; the tests assert the
//     placeholder forms.
//   - No paid cloud dependency: Tailscale is used on its free tier or
//     against a self-hosted headscale control plane; ZeroTier on its
//     free tier. Neither is required — raw WireGuard needs nothing but
//     the two peers' public keys.
//   - The generators emit config, never activation: the installers
//     install + validate; the operator runs `wg-quick up`, `tailscale
//     up`, or `zerotier-cli join` by hand (ADR-010).
package overlay

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"strings"
)

// WGPrivateKeyPlaceholder is rendered in place of the private key. The
// installer substitutes the real key from the 0600 key file at install
// time (never in render output, never logged).
const WGPrivateKeyPlaceholder = "@WG_PRIVATE_KEY@"

// WGPeer is one WireGuard peer (public key + endpoint + allowed IPs).
type WGPeer struct {
	PublicKey  string // base64, 44 chars, ends with '='
	Endpoint   string // host:port of the peer's WireGuard listener
	AllowedIPs []string
}

// WireGuardConfig renders a wg0.conf for nodeID with the given overlay
// address (a /32 inside the deployment's overlay range, 10.20.0.200/24
// carved from the top of the mesh /16 — see architecture.md). The
// private key is the placeholder; peers carry real public keys (public
// keys are not secrets).
func WireGuardConfig(nodeID, overlayIP string, peers []WGPeer) string {
	var b strings.Builder
	b.WriteString("# WireGuard overlay — node " + nodeID + "\n")
	b.WriteString("# NGP-FI generated artifact — DO NOT EDIT BY HAND\n")
	b.WriteString("# PrivateKey is a placeholder: the installer substitutes the real key\n")
	b.WriteString("# from /var/lib/ngpfi/secrets/wg0.key (0600) at install time. Never\n")
	b.WriteString("# commit a real private key, and never log it.\n")
	b.WriteString("# Activate by hand (ADR-010): wg-quick up wg0\n")
	b.WriteString("[Interface]\n")
	b.WriteString("PrivateKey = " + WGPrivateKeyPlaceholder + "\n")
	b.WriteString("Address = " + overlayIP + "/32\n")
	b.WriteString("ListenPort = 51820\n")
	for _, p := range peers {
		b.WriteString("\n[Peer]\n")
		b.WriteString("PublicKey = " + p.PublicKey + "\n")
		if p.Endpoint != "" {
			b.WriteString("Endpoint = " + p.Endpoint + "\n")
		}
		b.WriteString("AllowedIPs = " + strings.Join(p.AllowedIPs, ", ") + "\n")
		b.WriteString("PersistentKeepalive = 25\n")
	}
	return b.String()
}

var wgKeyRe = regexp.MustCompile(`^[A-Za-z0-9+/]{43}=$`)

// ValidateWGConfig checks a rendered wg0.conf structurally: one
// [Interface] with the private-key placeholder (never a real key),
// a valid Address, and per-[Peer] a well-formed base64 public key and
// valid AllowedIPs CIDRs. It returns every problem found.
func ValidateWGConfig(text string) []string {
	var errs []string
	if !strings.Contains(text, "[Interface]") {
		errs = append(errs, "wg0.conf: missing [Interface] section")
	}
	if !strings.Contains(text, "PrivateKey = "+WGPrivateKeyPlaceholder) {
		if strings.Contains(text, "PrivateKey = ") {
			errs = append(errs, "wg0.conf: PrivateKey must be the placeholder "+WGPrivateKeyPlaceholder+" (a real key must never be rendered)")
		} else {
			errs = append(errs, "wg0.conf: missing PrivateKey line")
		}
	}
	inPeer := false
	peerKeys := 0
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "[Peer]" {
			inPeer = true
			continue
		}
		if strings.HasPrefix(line, "[") {
			inPeer = false
			continue
		}
		if strings.HasPrefix(line, "Address = ") && !inPeer {
			ip := strings.TrimPrefix(line, "Address = ")
			if _, _, err := net.ParseCIDR(ip); err != nil && net.ParseIP(ip) == nil {
				errs = append(errs, fmt.Sprintf("wg0.conf: Address %q is not a valid IP/CIDR", ip))
			}
		}
		if inPeer && strings.HasPrefix(line, "PublicKey = ") {
			peerKeys++
			if k := strings.TrimPrefix(line, "PublicKey = "); !wgKeyRe.MatchString(k) {
				errs = append(errs, fmt.Sprintf("wg0.conf: PublicKey %q is not a 44-char base64 WireGuard key", k))
			}
		}
		if inPeer && strings.HasPrefix(line, "AllowedIPs = ") {
			for _, cidr := range strings.Split(strings.TrimPrefix(line, "AllowedIPs = "), ",") {
				cidr = strings.TrimSpace(cidr)
				if _, _, err := net.ParseCIDR(cidr); err != nil {
					errs = append(errs, fmt.Sprintf("wg0.conf: AllowedIPs entry %q is not a valid CIDR", cidr))
				}
			}
		}
	}
	if strings.Contains(text, "[Peer]") && peerKeys == 0 {
		errs = append(errs, "wg0.conf: [Peer] section without a PublicKey")
	}
	return errs
}

// TailscaleUpScript renders the operator command that attaches the node
// to the Tailscale overlay. The auth key is read from a 0600 secret file
// at run time — never a value in config or artifacts. --advertise-routes
// exposes the mesh subnet to the tailnet; --accept-dns=false keeps the
// NGP-FI split DNS authoritative for *.mesh.local.
func TailscaleUpScript(nodeID, authKeyFile, meshSubnet string) string {
	return "# Tailscale overlay — node " + nodeID + "\n" +
		"# NGP-FI generated artifact — DO NOT EDIT BY HAND\n" +
		"# Run by hand (ADR-010): sh /etc/ngpfi/overlay/tailscale-up.sh\n" +
		"# Auth key: " + authKeyFile + " (0600, operator-supplied; free tier or self-hosted headscale).\n" +
		"# No paid dependency: Tailscale free tier covers a deployment this size;\n" +
		"# headscale is the self-hosted alternative (see layers/l5-overlay/wireguard/README.md).\n" +
		"set -eu\n" +
		"tailscale up --authkey-file " + authKeyFile + " --hostname " + nodeID + " --advertise-routes=" + meshSubnet + " --accept-dns=false\n"
}

// ZeroTierNetworkIDPattern is a ZeroTier network id: 16 lowercase hex
// characters (the operator's network; free tier).
var zeroTierIDRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

// ValidateZeroTierNetworkID reports whether id is a well-formed
// ZeroTier network id.
func ValidateZeroTierNetworkID(id string) bool { return zeroTierIDRe.MatchString(id) }

// ZeroTierJoinScript renders the operator command that joins the node
// to a ZeroTier network. The network id is a placeholder: the operator
// supplies it (or the installer substitutes it from a 0600 secret
// file). Joining is an operator step, never done by the installer.
func ZeroTierJoinScript(nodeID string) string {
	return "# ZeroTier overlay — node " + nodeID + "\n" +
		"# NGP-FI generated artifact — DO NOT EDIT BY HAND\n" +
		"# Run by hand (ADR-010): sh /etc/ngpfi/overlay/zerotier-join.sh\n" +
		"# Network id: substitute @ZEROTIER_NETWORK_ID@ with the operator's 16-hex network id\n" +
		"# (free tier; see layers/l5-overlay/zerotier/README.md). Never commit a network id\n" +
		"# that grants access to a private network alongside the config.\n" +
		"set -eu\n" +
		"zerotier-cli join @ZEROTIER_NETWORK_ID@\n"
}

// ---- DTN hooks (Phase 3 contract; the DTN daemon lands in Phase 4) ----

// DTNHook is one hook the Phase 4 DTN daemon will honour. The hooks are
// a file-level contract, not code: the daemon watches the marker file
// (Phase 2, ADR-013) and the queue file, and the hook script
// (layers/l5-overlay/dtn/dtn-hook.sh) is what the operator / daemon
// invokes on uplink transitions.
type DTNHook struct {
	Name      string `json:"name"`
	On        string `json:"on"`         // uplink-up | p4-enter | p4-leave
	Action    string `json:"action"`     // flush-queue | enable-queue | disable-queue
	QueueFile string `json:"queue_file"` // <state-dir>/dtn-queue.json
}

// DTNHooks is the Phase 3 hook table (ADR-015). It is data the Phase 4
// daemon reads; nothing here sends, queues, or syncs a bundle.
var DTNHooks = []DTNHook{
	{Name: "p4-enter-enable-queue", On: "p4-enter", Action: "enable-queue", QueueFile: "dtn-queue.json"},
	{Name: "uplink-up-flush-queue", On: "uplink-up", Action: "flush-queue", QueueFile: "dtn-queue.json"},
	{Name: "p4-leave-disable-queue", On: "p4-leave", Action: "disable-queue", QueueFile: "dtn-queue.json"},
}

// DTNQueue is the dtn-queue.json schema the Phase 4 daemon will read and
// write. Bundles are opaque payloads with a destination and a size; the
// queue is a plain FIFO with an oldest-first flush on uplink-up.
type DTNQueue struct {
	Bundles []DTNBundle `json:"bundles"`
}

// DTNBundle is one queued bundle (ADR-019): opaque payload,
// destination, class, and sequence. Priority is empty in a Phase 3
// snapshot and reads as bulk; seq is the store sequence (FIFO within
// a class) and is 0 in a Phase 3 snapshot (order = file order).
type DTNBundle struct {
	ID          string `json:"id"`
	Destination string `json:"destination"`
	Bytes       int    `json:"bytes"`
	QueuedAt    string `json:"queued_at"` // RFC 3339
	Priority    string `json:"priority,omitempty"`
	Seq         uint64 `json:"seq,omitempty"`
}

// ValidateDTNQueue checks a dtn-queue.json document against the schema:
// bundles must have an id, a destination, and a non-negative size; a
// present priority must be a known class (absent reads as bulk in
// Phase 4); ids must be unique. A Phase 3 {"bundles":[]} document
// loads as empty.
func ValidateDTNQueue(data []byte) error {
	var q DTNQueue
	if err := json.Unmarshal(data, &q); err != nil {
		return fmt.Errorf("dtn-queue.json: invalid JSON: %w", err)
	}
	seen := map[string]bool{}
	for i, b := range q.Bundles {
		if b.ID == "" {
			return fmt.Errorf("dtn-queue.json: bundle %d has no id", i)
		}
		if b.Destination == "" {
			return fmt.Errorf("dtn-queue.json: bundle %s has no destination", b.ID)
		}
		if b.Bytes < 0 {
			return fmt.Errorf("dtn-queue.json: bundle %s has negative size", b.ID)
		}
		if b.Priority != "" && b.Priority != "interactive" && b.Priority != "bulk" && b.Priority != "background" {
			return fmt.Errorf("dtn-queue.json: bundle %s has unknown priority %q", b.ID, b.Priority)
		}
		if seen[b.ID] {
			return fmt.Errorf("dtn-queue.json: duplicate bundle id %q", b.ID)
		}
		seen[b.ID] = true
	}
	return nil
}

// ValidBase64Key reports whether s is a 44-char base64 WireGuard-style key.
func ValidBase64Key(s string) bool {
	if !wgKeyRe.MatchString(s) {
		return false
	}
	_, err := base64.StdEncoding.DecodeString(s)
	return err == nil
}
