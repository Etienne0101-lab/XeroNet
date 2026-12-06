package optimizer

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func goodNYC() Candidate {
	return Candidate{ID: "nycmesh-1234", SSID: "NYC Mesh — node-1234", Kind: KindNYCMesh, Up: true,
		SignalDBm: -55, LatencyMs: 25, LossPct: 1, BandwidthKbps: 25000, Portal: PortalNone}
}

func TestScoreBounds(t *testing.T) {
	// A perfect candidate scores 100; a terrible-but-eligible one scores low.
	perfect := Candidate{Up: true, SignalDBm: -30, LatencyMs: 5, LossPct: 0, BandwidthKbps: 50000, Portal: PortalNone}
	if got := Score(perfect); got != 100 {
		t.Fatalf("perfect candidate scored %v, want 100", got)
	}
	weak := Candidate{Up: true, SignalDBm: -85, LatencyMs: 490, LossPct: 50, BandwidthKbps: 300, Portal: PortalNone}
	if got := Score(weak); got >= 30 {
		t.Fatalf("weak candidate scored %v, want < 30", got)
	}
	// Portal-present scores 0 no matter how good the radio looks.
	portal := goodNYC()
	portal.Portal = PortalPresent
	if got := Score(portal); got != 0 {
		t.Fatalf("portal-present candidate scored %v, want 0", got)
	}
	// Score is a pure function: same input, same output.
	if Score(goodNYC()) != Score(goodNYC()) {
		t.Fatal("Score is not deterministic")
	}
}

func TestEligibility(t *testing.T) {
	cases := []struct {
		name string
		c    Candidate
		want bool
	}{
		{"good", goodNYC(), true},
		{"down", func() Candidate { c := goodNYC(); c.Up = false; return c }(), false},
		{"portal present", func() Candidate { c := goodNYC(); c.Portal = PortalPresent; return c }(), false},
		{"portal cleared", func() Candidate { c := goodNYC(); c.Portal = PortalCleared; return c }(), true},
		{"signal -86", func() Candidate { c := goodNYC(); c.SignalDBm = -86; return c }(), false},
		{"signal -85 boundary", func() Candidate { c := goodNYC(); c.SignalDBm = -85; return c }(), true},
		{"bandwidth 100", func() Candidate { c := goodNYC(); c.BandwidthKbps = 100; return c }(), false},
	}
	for _, tc := range cases {
		got, reason := Eligible(tc.c)
		if got != tc.want {
			t.Errorf("%s: eligible=%v, want %v (reason %q)", tc.name, got, tc.want, reason)
		}
		if !tc.want && !strings.Contains(reason, "portal") && !strings.Contains(reason, "signal") && !strings.Contains(reason, "bandwidth") && !strings.Contains(reason, "down") {
			t.Errorf("%s: ineligible reason %q names no cause", tc.name, reason)
		}
	}
	// The portal reason must name the operator action.
	portal := goodNYC()
	portal.Portal = PortalPresent
	_, reason := Eligible(portal)
	if !strings.Contains(reason, "ngpfi optimizer portal-clear nycmesh-1234") {
		t.Errorf("portal reason does not name the clear command: %q", reason)
	}
}

func TestRankAndSelect(t *testing.T) {
	link := Candidate{ID: "linknyc", SSID: "LinkNYC", Kind: KindLinkNYC, Up: true,
		SignalDBm: -62, LatencyMs: 40, LossPct: 2, BandwidthKbps: 10000, Portal: PortalPresent}
	far := Candidate{ID: "nycmesh-9876", SSID: "NYC Mesh — node-9876", Kind: KindNYCMesh, Up: true,
		SignalDBm: -72, LatencyMs: 60, LossPct: 3, BandwidthKbps: 8000, Portal: PortalNone}
	ranked := Rank([]Candidate{link, far, goodNYC()})
	if ranked[0].ID != "nycmesh-1234" {
		t.Fatalf("best candidate should be nycmesh-1234, got %s (score %v)", ranked[0].ID, ranked[0].Score)
	}
	// Portal-present LinkNYC ranks last (score 0) and is ineligible.
	if ranked[2].ID != "linknyc" || ranked[2].Eligible {
		t.Fatalf("portal-present LinkNYC should rank last and be ineligible: %+v", ranked[2])
	}
	sel, ok := Select([]Candidate{link, far, goodNYC()})
	if !ok || sel.ID != "nycmesh-1234" {
		t.Fatalf("Select picked %v (ok=%v), want nycmesh-1234", sel.ID, ok)
	}
	// Nothing eligible -> no selection.
	if _, ok := Select([]Candidate{link}); ok {
		t.Fatal("Select returned a candidate when only a portal-blocked network exists")
	}
	// Deterministic tie-break: equal scores prefer nycmesh over linknyc.
	a := Candidate{ID: "a", SSID: "AAA", Kind: KindLinkNYC, Up: true, SignalDBm: -60, LatencyMs: 30, LossPct: 0, BandwidthKbps: 10000, Portal: PortalNone}
	b := Candidate{ID: "b", SSID: "BBB", Kind: KindNYCMesh, Up: true, SignalDBm: -60, LatencyMs: 30, LossPct: 0, BandwidthKbps: 10000, Portal: PortalNone}
	ranked = Rank([]Candidate{a, b})
	if ranked[0].ID != "b" {
		t.Fatalf("tie-break should prefer nycmesh, got %s first", ranked[0].ID)
	}
}

func TestWinsP1(t *testing.T) {
	sel, _ := Select([]Candidate{goodNYC()})
	if !WinsP1(sel, false) {
		t.Fatal("high-scoring Wi-Fi (87) should win P1 from healthy DePIN (ref 70)")
	}
	weak := Candidate{ID: "w", SSID: "Weak", Kind: KindOther, Up: true, SignalDBm: -80, LatencyMs: 300, LossPct: 10, BandwidthKbps: 1000, Portal: PortalNone}
	wsel, ok := Select([]Candidate{weak})
	if !ok {
		t.Fatal("weak-but-eligible candidate should still be selectable")
	}
	if WinsP1(wsel, false) {
		t.Fatalf("low-scoring Wi-Fi (%v) should not win P1 from healthy DePIN", wsel.Score)
	}
	if !WinsP1(wsel, true) {
		t.Fatal("any eligible Wi-Fi should win P1 when DePIN is down")
	}
	portal := goodNYC()
	portal.Portal = PortalPresent
	psel := Scored{Candidate: portal, Score: Score(portal)}
	if WinsP1(psel, true) {
		t.Fatal("portal-present network must never win P1, even with DePIN down")
	}
}

func TestParseIWScan(t *testing.T) {
	sample := `BSS aa:bb:cc:dd:ee:01(on wlan0)
	TSF: 123
	freq: 2437
	signal: -55.00 dBm
	SSID: NYC Mesh - node-1234
BSS aa:bb:cc:dd:ee:02(on wlan0)
	signal: -62.00 dBm
	SSID: LinkNYC
BSS aa:bb:cc:dd:ee:03(on wlan0)
	signal: -70.00 dBm
	SSID: NYC Mesh - node-1234
`
	cands := ParseIWScan(sample)
	if len(cands) != 2 {
		t.Fatalf("expected 2 unique SSIDs, got %d: %+v", len(cands), cands)
	}
	if cands[0].Kind != KindNYCMesh || cands[0].SignalDBm != -55 {
		t.Fatalf("first candidate wrong: %+v", cands[0])
	}
	if cands[1].Kind != KindLinkNYC {
		t.Fatalf("second candidate should be linknyc, got %+v", cands[1])
	}
	// Duplicate SSID keeps the strongest BSS.
	if cands[0].BSSID != "aa:bb:cc:dd:ee:01" {
		t.Fatalf("duplicate SSID kept the weaker BSS: %s", cands[0].BSSID)
	}
	if got := ParseIWScan(""); len(got) != 0 {
		t.Fatalf("empty scan should yield no candidates, got %v", got)
	}
}

func TestIWAttachUnprovisioned(t *testing.T) {
	runner := func(ctx context.Context, name string, args ...string) (string, error) {
		if name == "wpa_cli" && len(args) > 0 && args[len(args)-1] == "list_networks" {
			return "network id\tssid\tbssid\tflags\n0\tOtherNet\tany\t[CURRENT]\n", nil
		}
		return "", fmt.Errorf("unexpected call %s %v", name, args)
	}
	s := &IWScanner{Interface: "wlan0", Runner: runner}
	err := s.Attach(context.Background(), "ssid-NYC-Mesh---node-1234")
	if err == nil || !strings.Contains(err.Error(), "not provisioned") || !strings.Contains(err.Error(), "wifi-client.conf") {
		t.Fatalf("attach to unprovisioned network should fail naming the operator step, got: %v", err)
	}
}

func TestIWAttachSuccess(t *testing.T) {
	calls := 0
	runner := func(ctx context.Context, name string, args ...string) (string, error) {
		calls++
		joined := strings.Join(args, " ")
		switch {
		case strings.HasSuffix(joined, "list_networks"):
			return "network id\tssid\tbssid\tflags\n0\tNYC Mesh - node-1234\tany\t[CURRENT]\n", nil
		case strings.Contains(joined, "select_network"):
			return "OK\n", nil
		case strings.HasSuffix(joined, "status"):
			return "wpa_state=COMPLETED\nssid=NYC Mesh - node-1234\n", nil
		}
		return "", fmt.Errorf("unexpected call %s %v", name, args)
	}
	s := &IWScanner{Interface: "wlan0", Runner: runner}
	if err := s.Attach(context.Background(), "ssid-NYC-Mesh---node-1234"); err != nil {
		t.Fatalf("attach should succeed: %v", err)
	}
	if calls < 3 {
		t.Fatalf("expected >= 3 wpa_cli calls, got %d", calls)
	}
}

func TestCheckPortalHTTP(t *testing.T) {
	// 204 -> none; redirect -> present. Uses httptest servers via a
	// custom client so no real network is touched.
	portal := newPortalTestServer(302)
	defer portal.Close()
	noPortal := newPortalTestServer(204)
	defer noPortal.Close()

	st, err := checkPortalAgainst(portal.URL)
	if err != nil || st != PortalPresent {
		t.Fatalf("302 should mean portal present, got %v, %v", st, err)
	}
	st, err = checkPortalAgainst(noPortal.URL)
	if err != nil || st != PortalNone {
		t.Fatalf("204 should mean no portal, got %v, %v", st, err)
	}
}

func newPortalTestServer(status int) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
	}))
}

func checkPortalAgainst(url string) (PortalState, error) {
	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return checkPortalURLs(context.Background(), client, []string{url})
}
