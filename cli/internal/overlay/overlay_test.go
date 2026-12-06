package overlay

import (
	"strings"
	"testing"
)

// A real-format WireGuard public key (44-char base64). This is a PUBLIC
// key, generated for this test only — it is not a secret and grants
// nothing without its private half, which is never rendered or stored.
const testPubKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="

func TestWireGuardConfigPlaceholder(t *testing.T) {
	cfg := WireGuardConfig("gn-01", "10.20.0.201", []WGPeer{
		{PublicKey: testPubKey, Endpoint: "203.0.113.10:51820", AllowedIPs: []string{"10.20.0.202/32"}},
	})
	if !strings.Contains(cfg, "PrivateKey = "+WGPrivateKeyPlaceholder) {
		t.Error("wg0.conf must render the private-key placeholder, never a key value")
	}
	if strings.Contains(cfg, "PrivateKey = AAAA") {
		t.Error("wg0.conf renders a key value")
	}
	if !strings.Contains(cfg, "Address = 10.20.0.201/32") {
		t.Error("wg0.conf missing the overlay Address")
	}
	if !strings.Contains(cfg, "PublicKey = "+testPubKey) {
		t.Error("wg0.conf missing the peer public key")
	}
	if errs := ValidateWGConfig(cfg); len(errs) != 0 {
		t.Errorf("generated wg0.conf fails validation: %v", errs)
	}
}

func TestValidateWGConfigRejects(t *testing.T) {
	// A real private key value in place of the placeholder is rejected.
	bad := "[Interface]\nPrivateKey = " + testPubKey + "\nAddress = 10.20.0.201/32\nListenPort = 51820\n"
	if errs := ValidateWGConfig(bad); len(errs) == 0 {
		t.Error("a rendered real private key must be rejected")
	}
	// A malformed public key is rejected.
	badPeer := "[Interface]\nPrivateKey = " + WGPrivateKeyPlaceholder + "\nAddress = 10.20.0.201/32\n\n[Peer]\nPublicKey = not-a-key\nAllowedIPs = 10.20.0.202/32\n"
	if errs := ValidateWGConfig(badPeer); len(errs) == 0 {
		t.Error("a malformed peer public key must be rejected")
	}
	// A bad AllowedIPs CIDR is rejected.
	badCIDR := "[Interface]\nPrivateKey = " + WGPrivateKeyPlaceholder + "\nAddress = 10.20.0.201/32\n\n[Peer]\nPublicKey = " + testPubKey + "\nAllowedIPs = 10.20.0.202\n"
	if errs := ValidateWGConfig(badCIDR); len(errs) == 0 {
		t.Error("a non-CIDR AllowedIPs entry must be rejected")
	}
}

func TestZeroTierNetworkID(t *testing.T) {
	if !ValidateZeroTierNetworkID("a1b2c3d4e5f60718") {
		t.Error("16-hex network id must validate")
	}
	for _, bad := range []string{"", "A1B2C3D4E5F60718", "a1b2c3d4e5f6071", "a1b2c3d4e5f607189", "zzzzzzzzzzzzzzzz"} {
		if ValidateZeroTierNetworkID(bad) {
			t.Errorf("network id %q must not validate", bad)
		}
	}
	script := ZeroTierJoinScript("gn-01")
	if !strings.Contains(script, "@ZEROTIER_NETWORK_ID@") {
		t.Error("zerotier join script must carry the network-id placeholder, never a value")
	}
}

func TestTailscaleScriptReferencesSecretFile(t *testing.T) {
	s := TailscaleUpScript("gn-01", "/var/lib/ngpfi/secrets/tailscale.authkey", "10.20.0.0/16")
	if !strings.Contains(s, "--authkey-file /var/lib/ngpfi/secrets/tailscale.authkey") {
		t.Error("tailscale script must read the auth key from the secret file")
	}
	if !strings.Contains(s, "--advertise-routes=10.20.0.0/16") {
		t.Error("tailscale script must advertise the mesh subnet")
	}
	if strings.Contains(s, "authkey") && strings.Count(s, "tskey-") > 0 {
		t.Error("tailscale script must never contain an auth key value")
	}
}

// DTN hooks (Phase 3 contract): the hook table names real transitions
// and the queue schema validates — the daemon itself is Phase 4 and is
// NOT built here.
func TestDTNHooksAndQueueSchema(t *testing.T) {
	if len(DTNHooks) != 3 {
		t.Fatalf("expected 3 DTN hooks, got %d", len(DTNHooks))
	}
	for _, h := range DTNHooks {
		if h.QueueFile != "dtn-queue.json" {
			t.Errorf("hook %s points at the wrong queue file: %q", h.Name, h.QueueFile)
		}
	}
	good := []byte(`{"bundles":[{"id":"b1","destination":"ngpfi/mesh/mbn-02","bytes":1200,"queued_at":"2026-12-05T18:00:00Z"}]}`)
	if err := ValidateDTNQueue(good); err != nil {
		t.Errorf("valid queue rejected: %v", err)
	}
	for _, bad := range [][]byte{
		[]byte(`{not json`),
		[]byte(`{"bundles":[{"destination":"x","bytes":1}]}`),
		[]byte(`{"bundles":[{"id":"b1","destination":"x","bytes":-5}]}`),
	} {
		if err := ValidateDTNQueue(bad); err == nil {
			t.Errorf("invalid queue accepted: %s", bad)
		}
	}
}

func TestValidBase64Key(t *testing.T) {
	if !ValidBase64Key(testPubKey) {
		t.Error("44-char base64 key must validate")
	}
	if ValidBase64Key("short") || ValidBase64Key("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA") {
		t.Error("malformed keys must not validate")
	}
}
