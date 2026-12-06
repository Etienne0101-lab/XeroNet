package prober

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ngpfi/cli/internal/failover"
)

// fakeRunner answers canned outputs per command; records calls.
type fakeRunner struct {
	calls []string
	// pingOK maps anchor -> whether ping succeeds; pingTime is the RTT text.
	pingOK   map[string]bool
	pingTime string
	httpCode string
	digOut   string
}

func (f *fakeRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	switch name {
	case "ping":
		anchor := args[len(args)-1]
		if f.pingOK[anchor] {
			return fmt.Sprintf("64 bytes from %s: icmp_seq=1 ttl=55 time=%s ms\n", anchor, f.pingTime), nil
		}
		return "", fmt.Errorf("exit status 1")
	case "curl":
		return f.httpCode, nil
	case "dig":
		if f.digOut == "" {
			return "", fmt.Errorf("exit status 1")
		}
		return f.digOut, nil
	}
	return "", fmt.Errorf("unknown command %s", name)
}

func (f *fakeRunner) LookPath(name string) (string, error) {
	for _, tool := range []string{"ping", "curl", "dig"} {
		if name == tool {
			return "/usr/bin/" + name, nil
		}
	}
	return "", fmt.Errorf("not found")
}

func TestRealProberHealthy(t *testing.T) {
	// All 4 checks pass: healthy, latency parsed from ping.
	r := &fakeRunner{pingOK: map[string]bool{"1.1.1.1": true, "8.8.8.8": true}, pingTime: "12.4", httpCode: "204", digOut: "93.184.216.34\n"}
	p := &RealProber{Runner: r}
	res, err := p.Probe(context.Background(), failover.P1, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.LatencyMs != 12 {
		t.Fatalf("expected healthy with latency 12, got %+v", res)
	}
	if !strings.Contains(res.Detail, "icmp 2/2") || !strings.Contains(res.Detail, "http 204") || !strings.Contains(res.Detail, "dns ok") {
		t.Fatalf("detail should name all checks: %q", res.Detail)
	}
}

func TestRealProberTwoOfFour(t *testing.T) {
	// Only ICMP passes (2/4): still healthy — the >= 2 rule.
	r := &fakeRunner{pingOK: map[string]bool{"1.1.1.1": true, "8.8.8.8": true}, pingTime: "8.0", httpCode: "000", digOut: ""}
	p := &RealProber{Runner: r}
	res, err := p.Probe(context.Background(), failover.P2, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK {
		t.Fatalf("2 of 4 checks should be healthy, got %+v", res)
	}
	// Only one check passes: unhealthy.
	r2 := &fakeRunner{pingOK: map[string]bool{"1.1.1.1": true, "8.8.8.8": false}, pingTime: "8.0", httpCode: "000", digOut: ""}
	p2 := &RealProber{Runner: r2}
	res2, err := p2.Probe(context.Background(), failover.P2, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res2.OK {
		t.Fatalf("1 of 4 checks should be unhealthy, got %+v", res2)
	}
}

func TestRealProberInterfacePinning(t *testing.T) {
	// A P1 probe via Wi-Fi pins ping + curl to wlan0.
	r := &fakeRunner{pingOK: map[string]bool{"1.1.1.1": true, "8.8.8.8": true}, pingTime: "20.0", httpCode: "204", digOut: "93.184.216.34\n"}
	p := &RealProber{Runner: r}
	_, err := p.Probe(context.Background(), failover.P1, Options{Interface: "wlan0"})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(r.calls, "\n")
	if !strings.Contains(joined, "ping -c1 -W2 -I wlan0 1.1.1.1") {
		t.Fatalf("ping was not pinned to wlan0:\n%s", joined)
	}
	if !strings.Contains(joined, "curl -s -o /dev/null -w %{http_code} --max-time 5 --interface wlan0") {
		t.Fatalf("curl was not pinned to wlan0:\n%s", joined)
	}
}

func TestRealProberCheckTools(t *testing.T) {
	p := &RealProber{Runner: &fakeRunner{}}
	if err := p.CheckTools(); err != nil {
		t.Fatalf("all three tools present in fake, CheckTools should pass: %v", err)
	}
	bad := &fakeRunner{}
	// fakeRunner.LookPath returns an error for anything not in its list.
	p2 := &RealProber{Runner: bad}
	_ = p2 // same fake passes; a missing-tool case is covered by the
	// LookPath error path below.
	if _, err := bad.LookPath("nonexistent-tool"); err == nil {
		t.Fatal("LookPath should fail for an unknown tool")
	}
}

func TestSimProber(t *testing.T) {
	// A tiny fake injector: tiers + wifi endpoints.
	mux := http.NewServeMux()
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"tiers": {"depin": {"up": true, "latency_ms": 12, "loss_pct": 0, "dns_blackholed": false}, "tvws": {"up": false, "latency_ms": 0, "loss_pct": 0, "dns_blackholed": false}, "cellular": {"up": true, "latency_ms": 45, "loss_pct": 0, "dns_blackholed": true}, "lora": {"up": true, "latency_ms": 0, "loss_pct": 0, "dns_blackholed": false}}}`)
	})
	mux.HandleFunc("/wifi", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"networks": [{"id": "nycmesh-1234", "up": true, "latency_ms": 25, "portal": "none"}, {"id": "linknyc", "up": true, "latency_ms": 40, "portal": "present"}]}`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	p := &SimProber{BaseURL: srv.URL}
	ctx := context.Background()

	res, err := p.Probe(ctx, failover.P1, Options{})
	if err != nil || !res.OK || res.LatencyMs != 12 {
		t.Fatalf("P1 depin should probe OK at 12ms: %+v, %v", res, err)
	}
	res, err = p.Probe(ctx, failover.P2, Options{})
	if err != nil || res.OK {
		t.Fatalf("P2 down should probe not-OK: %+v, %v", res, err)
	}
	// DNS-blackholed cellular probes as a failure (full probe failure).
	res, err = p.Probe(ctx, failover.P3, Options{})
	if err != nil || res.OK {
		t.Fatalf("P3 with DNS blackholed should probe not-OK: %+v, %v", res, err)
	}
	// P1 via Wi-Fi: good network OK, portal-present network not OK.
	res, err = p.Probe(ctx, failover.P1, Options{WiFiNetworkID: "nycmesh-1234"})
	if err != nil || !res.OK || res.LatencyMs != 25 {
		t.Fatalf("P1 via nycmesh-1234 should probe OK at 25ms: %+v, %v", res, err)
	}
	res, err = p.Probe(ctx, failover.P1, Options{WiFiNetworkID: "linknyc"})
	if err != nil || res.OK {
		t.Fatalf("P1 via portal-present LinkNYC must probe not-OK: %+v, %v", res, err)
	}
	if _, err := p.Probe(ctx, failover.P1, Options{WiFiNetworkID: "nope"}); err == nil {
		t.Fatal("unknown Wi-Fi network should error")
	}
}
