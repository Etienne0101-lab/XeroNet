package routing

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"ngpfi/cli/internal/failover"
)

func TestModelDriverRoundTrip(t *testing.T) {
	dir := t.TempDir()
	d := &ModelDriver{StateDir: dir}
	if err := d.SetActive(context.Background(), failover.P2, "eth0"); err != nil {
		t.Fatal(err)
	}
	tier, iface, table, mark := d.Current()
	if tier != failover.P2 || iface != "eth0" || table != "tvws" || mark != "0x2" {
		t.Fatalf("Current() = %v %q %q %q, want P2 eth0 tvws 0x2", tier, iface, table, mark)
	}
	data, err := os.ReadFile(d.Path())
	if err != nil {
		t.Fatal(err)
	}
	var m Model
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if m.ActiveTier != "P2" || m.Driver != "sim" {
		t.Fatalf("model file wrong: %+v", m)
	}
	// A fresh driver reads the persisted model back.
	d2 := &ModelDriver{StateDir: dir}
	tier, _, _, _ = d2.Current()
	if tier != failover.P2 {
		t.Fatalf("fresh driver Current() = %v, want P2", tier)
	}
	// P4 records the no-IP-route note.
	if err := d.SetActive(context.Background(), failover.P4, ""); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(d.Path())
	if !strings.Contains(string(data), "DTN queue") {
		t.Fatalf("P4 model should note the DTN/deadmesh path: %s", data)
	}
}

// fakeRunner records ip invocations and answers canned output.
type fakeRunner struct {
	calls []string
	rules string // output of `ip rule show`
	route string // output of `ip route show default dev <iface>`
	fail  map[string]bool
}

func (f *fakeRunner) Run(ctx context.Context, args ...string) (string, error) {
	call := "ip " + strings.Join(args, " ")
	f.calls = append(f.calls, call)
	if f.fail != nil && f.fail[call] {
		return "", fmt.Errorf("exit status 1")
	}
	switch {
	case strings.HasPrefix(call, "ip rule show"):
		return f.rules, nil
	case strings.HasPrefix(call, "ip route show default"):
		return f.route, nil
	}
	return "", nil
}

func TestIPDriverCommandSequence(t *testing.T) {
	f := &fakeRunner{
		rules: "0:\tfrom all lookup local\n32766:\tfrom all lookup main\n",
		route: "default via 192.168.1.1 dev eth0 proto dhcp metric 100\n",
	}
	d := &IPDriver{Runner: f}
	if err := d.SetActive(context.Background(), failover.P1, "eth0"); err != nil {
		t.Fatalf("SetActive P1 failed: %v", err)
	}
	joined := strings.Join(f.calls, "\n")
	// Static rules for all four tiers, then the default-route switch
	// (main table + depin table) via the discovered gateway.
	for _, want := range []string{
		"ip rule add prio 101 fwmark 0x1 lookup depin",
		"ip rule add prio 102 fwmark 0x2 lookup tvws",
		"ip rule add prio 103 fwmark 0x3 lookup cell",
		"ip rule add prio 104 fwmark 0x4 lookup lora",
		"ip route replace default via 192.168.1.1 dev eth0",
		"ip route replace default via 192.168.1.1 dev eth0 table depin",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing command %q in:\n%s", want, joined)
		}
	}
	// Second switch reuses the installed rules (no duplicate adds).
	before := len(f.calls)
	if err := d.SetActive(context.Background(), failover.P3, "wwan0"); err != nil {
		t.Fatalf("SetActive P3 failed: %v", err)
	}
	for _, c := range f.calls[before:] {
		if strings.Contains(c, "ip rule add") {
			t.Errorf("rules were re-added on second switch: %s", c)
		}
	}
	if !strings.Contains(strings.Join(f.calls[before:], "\n"), "ip route replace default via 192.168.1.1 dev wwan0 table cell") {
		t.Errorf("P3 switch missing cell-table route:\n%s", strings.Join(f.calls, "\n"))
	}
	// P4: no default route, only the rule install (already done).
	before = len(f.calls)
	if err := d.SetActive(context.Background(), failover.P4, ""); err != nil {
		t.Fatalf("SetActive P4 failed: %v", err)
	}
	for _, c := range f.calls[before:] {
		if strings.Contains(c, "route replace") {
			t.Errorf("P4 must not install a default route: %s", c)
		}
	}
	tier, _, table, mark := d.Current()
	if tier != failover.P4 || table != "lora" || mark != "0x4" {
		t.Fatalf("Current() after P4 = %v %q %q, want P4 lora 0x4", tier, table, mark)
	}
}

func TestIPDriverDevOnlyRoute(t *testing.T) {
	// Point-to-point interface: no "via" in the route output.
	f := &fakeRunner{rules: "", route: "default dev ppp0 proto static\n"}
	d := &IPDriver{Runner: f}
	if err := d.SetActive(context.Background(), failover.P3, "ppp0"); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(f.calls, "\n")
	if !strings.Contains(joined, "ip route replace default dev ppp0\n") && !strings.Contains(joined, "ip route replace default dev ppp0") {
		t.Fatalf("expected dev-only default route:\n%s", joined)
	}
	if strings.Contains(joined, "via") {
		t.Fatalf("dev-only route must not invent a gateway:\n%s", joined)
	}
}

func TestIPDriverRuleFailure(t *testing.T) {
	f := &fakeRunner{rules: "", fail: map[string]bool{"ip rule show": true}}
	d := &IPDriver{Runner: f}
	if err := d.SetActive(context.Background(), failover.P1, "eth0"); err == nil {
		t.Fatal("SetActive should fail when `ip rule show` fails (no CAP_NET_ADMIN)")
	}
}
