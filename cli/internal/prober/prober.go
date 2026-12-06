// Package prober implements uplink health probes (§6.2 R1): ICMP to two
// anchors + HTTP 204 + DNS resolve, one probe per tier per interval.
// A tier is healthy when at least 2 of the 4 checks pass; the failover
// state machine (R2/R4) turns consecutive results into Up/Down.
//
// Two backends share this interface: Sim (fault-injector HTTP API — the
// sim harness and chaos tests) and Real (ping/curl/dig on the gateway).
// Swapping backends is a config change only (ADR-005). The prober
// performs no routing changes and holds no state beyond a cache of the
// last result per tier.
package prober

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"ngpfi/cli/internal/failover"
)

// Anchors for the real prober. Public anycast resolvers / connectivity
// endpoints; overridable in tests via RealProber fields. These are
// well-known public service addresses, not credentials or secrets.
var (
	ICMPAnchors = []string{"1.1.1.1", "8.8.8.8"}
	HTTP204URL  = "http://connectivitycheck.gstatic.com/generate_204"
	DNSName     = "example.com"
)

// Result is one probe of one tier.
type Result struct {
	Tier      failover.Tier `json:"tier"`
	OK        bool          `json:"ok"`
	LatencyMs int           `json:"latency_ms"` // -1 when no ICMP reply arrived
	Detail    string        `json:"detail"`     // e.g. "icmp 2/2, http 204, dns ok"
	At        time.Time     `json:"at"`
}

// Options tune one probe call.
type Options struct {
	// Interface pins the probe to one egress interface (e.g. "wlan0"
	// for a P1 probe via the optimizer's Wi-Fi network). Empty means
	// the default route.
	Interface string
	// WiFiNetworkID, when set, probes P1 over the named NYC Wi-Fi
	// network instead of DePIN (sim backend only; the real backend
	// uses Interface).
	WiFiNetworkID string
}

// Prober probes one tier.
type Prober interface {
	Probe(ctx context.Context, tier failover.Tier, opts Options) (Result, error)
}

// CheckTools reports whether the real prober can run on this host.
// The daemon calls it at startup and fails fast with a clear message
// instead of taking every tier down for lack of ping.
func (p *RealProber) CheckTools() error {
	for _, tool := range []string{"ping", "curl", "dig"} {
		if _, err := p.runner().LookPath(tool); err != nil {
			return fmt.Errorf("real prober needs %q on PATH: %w", tool, err)
		}
	}
	return nil
}

// --- Sim prober ----------------------------------------------------------

// SimProber reads tier state from the fault injector. A tier probes OK
// when it is up and its DNS is not blackholed; latency is the tier's
// configured latency. A P1 probe with WiFiNetworkID reads the named
// Wi-Fi network instead: OK when the network is up and its portal is
// not present (portal-present means no traffic may flow, so the probe
// must fail). DNS blackholing is modelled as a full probe failure:
// a tier that cannot resolve cannot serve Internet traffic.
type SimProber struct {
	BaseURL string // e.g. http://127.0.0.1:8901
	Client  *http.Client
}

type injectorTier struct {
	Up            bool `json:"up"`
	LatencyMs     int  `json:"latency_ms"`
	LossPct       int  `json:"loss_pct"`
	DNSBlackholed bool `json:"dns_blackholed"`
}

type injectorStatus struct {
	Tiers map[string]injectorTier `json:"tiers"`
}

type wifiNetwork struct {
	ID        string `json:"id"`
	Up        bool   `json:"up"`
	LatencyMs int    `json:"latency_ms"`
	Portal    string `json:"portal"`
}

type wifiList struct {
	Networks []wifiNetwork `json:"networks"`
}

func (s *SimProber) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return &http.Client{Timeout: 5 * time.Second}
}

func (s *SimProber) get(ctx context.Context, path string, out interface{}) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.BaseURL+path, nil)
	if err != nil {
		return err
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fault injector %s: HTTP %d", path, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (s *SimProber) Probe(ctx context.Context, tier failover.Tier, opts Options) (Result, error) {
	now := time.Now()
	if tier == failover.P1 && opts.WiFiNetworkID != "" {
		var list wifiList
		if err := s.get(ctx, "/wifi", &list); err != nil {
			return Result{}, err
		}
		for _, n := range list.Networks {
			if n.ID != opts.WiFiNetworkID {
				continue
			}
			ok := n.Up && n.Portal != "present"
			detail := fmt.Sprintf("wifi %s up=%v portal=%s", n.ID, n.Up, n.Portal)
			return Result{Tier: tier, OK: ok, LatencyMs: n.LatencyMs, Detail: detail, At: now}, nil
		}
		return Result{}, fmt.Errorf("sim prober: unknown Wi-Fi network %q", opts.WiFiNetworkID)
	}
	var st injectorStatus
	if err := s.get(ctx, "/status", &st); err != nil {
		return Result{}, err
	}
	name := failover.TierNames[tier]
	t, ok := st.Tiers[name]
	if !ok {
		return Result{}, fmt.Errorf("sim prober: unknown tier %q", name)
	}
	okProbe := t.Up && !t.DNSBlackholed
	detail := fmt.Sprintf("sim up=%v dns_blackholed=%v latency_ms=%d", t.Up, t.DNSBlackholed, t.LatencyMs)
	return Result{Tier: tier, OK: okProbe, LatencyMs: t.LatencyMs, Detail: detail, At: now}, nil
}

// --- Real prober ---------------------------------------------------------

// Runner executes a command and returns its combined stdout. The
// default runner shells out to the real binaries; tests inject a fake.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (string, error)
	LookPath(name string) (string, error)
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	return runCmd(ctx, name, args...)
}

func (execRunner) LookPath(name string) (string, error) { return lookPath(name) }

// RealProber probes with ping (ICMP x2 anchors), curl (HTTP 204), and
// dig (DNS resolve). A tier is healthy when >= 2 of the 4 checks pass
// (R1). Latency is the first anchor's ping RTT in ms, or -1 when no
// ICMP reply arrived.
type RealProber struct {
	Runner       Runner
	Anchors      []string // default ICMPAnchors
	HTTP204      string   // default HTTP204URL
	DNS          string   // default DNSName
	PingTimeoutS int      // default 2
	HTTPTimeoutS int      // default 5
}

func (p *RealProber) runner() Runner {
	if p.Runner != nil {
		return p.Runner
	}
	return execRunner{}
}

func (p *RealProber) anchors() []string {
	if len(p.Anchors) > 0 {
		return p.Anchors
	}
	return ICMPAnchors
}

var pingTimeRe = regexp.MustCompile(`time=([0-9]+(?:\.[0-9]+)?)\s*ms`)

func (p *RealProber) Probe(ctx context.Context, tier failover.Tier, opts Options) (Result, error) {
	now := time.Now()
	timeout := p.PingTimeoutS
	if timeout <= 0 {
		timeout = 2
	}
	httpTimeout := p.HTTPTimeoutS
	if httpTimeout <= 0 {
		httpTimeout = 5
	}
	dnsName := p.DNS
	if dnsName == "" {
		dnsName = DNSName
	}
	httpURL := p.HTTP204
	if httpURL == "" {
		httpURL = HTTP204URL
	}

	passed := 0
	latency := -1
	var notes []string
	icmpOK := 0
	for _, anchor := range p.anchors() {
		args := []string{"-c1", "-W" + strconv.Itoa(timeout)}
		if opts.Interface != "" {
			args = append(args, "-I", opts.Interface)
		}
		args = append(args, anchor)
		out, err := p.runner().Run(ctx, "ping", args...)
		if err == nil {
			icmpOK++
			if latency < 0 {
				if m := pingTimeRe.FindStringSubmatch(out); m != nil {
					if v, err := strconv.ParseFloat(m[1], 64); err == nil {
						latency = int(v + 0.5)
					}
				}
			}
		}
	}
	passed += icmpOK
	notes = append(notes, fmt.Sprintf("icmp %d/%d", icmpOK, len(p.anchors())))

	curlArgs := []string{"-s", "-o", "/dev/null", "-w", "%{http_code}", "--max-time", strconv.Itoa(httpTimeout)}
	if opts.Interface != "" {
		curlArgs = append(curlArgs, "--interface", opts.Interface)
	}
	curlArgs = append(curlArgs, httpURL)
	if out, err := p.runner().Run(ctx, "curl", curlArgs...); err == nil && strings.TrimSpace(out) == "204" {
		passed++
		notes = append(notes, "http 204")
	} else {
		notes = append(notes, "http fail")
	}

	digArgs := []string{"+short", "+time=2", "+tries=1", dnsName}
	if out, err := p.runner().Run(ctx, "dig", digArgs...); err == nil && strings.TrimSpace(out) != "" {
		passed++
		notes = append(notes, "dns ok")
	} else {
		notes = append(notes, "dns fail")
	}

	// DNS is interface-agnostic here (dig has no portable bind flag):
	// the two ICMP checks + the HTTP check are interface-bound, which
	// is what proves the probed path carries traffic.
	ok := passed >= 2
	return Result{Tier: tier, OK: ok, LatencyMs: latency, Detail: strings.Join(notes, ", "), At: now}, nil
}
