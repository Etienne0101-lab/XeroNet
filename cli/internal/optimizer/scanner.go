package optimizer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// --- Sim scanner: fault-injector HTTP API -------------------------------

// SimScanner talks to sim/uplink-fault-injector's /wifi endpoints. It
// is the backend the sim harness and chaos tests drive; swapping it for
// the IW scanner is a config change only (ADR-005).
type SimScanner struct {
	BaseURL string // e.g. http://127.0.0.1:8901
	Client  *http.Client
}

func (s *SimScanner) Name() string { return "sim" }

type wifiList struct {
	Networks []Candidate `json:"networks"`
}

func (s *SimScanner) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return &http.Client{Timeout: 5 * time.Second}
}

func (s *SimScanner) get(ctx context.Context, path string, out interface{}) error {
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

func (s *SimScanner) post(ctx context.Context, path string, body interface{}) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.BaseURL+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fault injector %s: HTTP %d", path, resp.StatusCode)
	}
	return nil
}

func (s *SimScanner) Scan(ctx context.Context) ([]Candidate, error) {
	var list wifiList
	if err := s.get(ctx, "/wifi", &list); err != nil {
		return nil, err
	}
	return list.Networks, nil
}

func (s *SimScanner) Attach(ctx context.Context, id string) error {
	return s.post(ctx, "/wifi/"+id+"/attach", nil)
}

func (s *SimScanner) Detach(ctx context.Context, id string) error {
	return s.post(ctx, "/wifi/"+id+"/detach", nil)
}

func (s *SimScanner) PortalState(ctx context.Context, id string) (PortalState, error) {
	cands, err := s.Scan(ctx)
	if err != nil {
		return "", err
	}
	for _, c := range cands {
		if c.ID == id {
			return c.Portal, nil
		}
	}
	return "", fmt.Errorf("sim scanner: unknown network %q", id)
}

func (s *SimScanner) ClearPortal(ctx context.Context, id string) error {
	return s.post(ctx, "/wifi/"+id+"/portal", map[string]string{"state": "cleared"})
}

// --- Real scanner: `iw` scan + `wpa_cli` attach -------------------------

// PortalCheckURL is the connectivity-check endpoint used to detect a
// captive portal: a real 204 means no portal; anything else (redirect
// or 200 with a body) means a portal is intercepting traffic.
const PortalCheckURL = "http://connectivitycheck.gstatic.com/generate_204"

// PortalCheckFallback is the second check URL, used when the first is
// unreachable for reasons other than a portal.
const PortalCheckFallback = "http://captive.apple.com/hotspot-detect.html"

// IWScanner discovers networks with `iw dev <iface> scan` and attaches
// with `wpa_cli`. It never reads or writes credentials: the network
// blocks live in the operator's wpa_supplicant secret file (installed
// by installers/install-gateway.sh step 9); Attach only selects a
// network the operator already provisioned, and fails plainly when the
// SSID is not in wpa_supplicant.
type IWScanner struct {
	Interface string
	Runner    func(ctx context.Context, name string, args ...string) (string, error)
	// CheckPortal performs the HTTP 204 portal check; override in tests.
	CheckPortal func(ctx context.Context) (PortalState, error)
}

func (s *IWScanner) Name() string { return "iw" }

func (s *IWScanner) run(ctx context.Context, name string, args ...string) (string, error) {
	if s.Runner != nil {
		return s.Runner(ctx, name, args...)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.Output()
	return string(out), err
}

// Scan runs `iw dev <iface> scan` and parses BSS lines. A network is
// listed once (strongest BSS wins when an SSID is seen twice).
func (s *IWScanner) Scan(ctx context.Context) ([]Candidate, error) {
	out, err := s.run(ctx, "iw", "dev", s.Interface, "scan")
	if err != nil {
		return nil, fmt.Errorf("iw scan on %s failed: %w (no Wi-Fi hardware or iw not installed)", s.Interface, err)
	}
	return ParseIWScan(out), nil
}

func normalizeSSID(s string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), " ", "-"))
}

// ParseIWScan parses `iw scan` output into candidates. SSIDs are
// classified by name: nycmesh* / *mesh* -> nycmesh, linknyc* -> linknyc,
// anything else -> other. Signal/latency/loss/bandwidth are unknown
// from a scan alone — the daemon fills them by probing after attach —
// so Scan reports them as zero and the optimizer scores the network
// only after its first probe. Portal state is likewise unknown until
// the 204 check runs; Scan reports PortalNone and PortalState()
// (below) is the authority.
func ParseIWScan(out string) []Candidate {
	bssRe := regexp.MustCompile(`(?m)^BSS ([0-9a-f:]{17})`)
	ssidRe := regexp.MustCompile(`(?m)^\s+SSID: (.*)$`)
	sigRe := regexp.MustCompile(`(?m)^\s+signal: (-?[0-9]+(?:\.[0-9]+)?) dBm`)
	bySSID := map[string]*Candidate{}
	var order []string
	var cur *Candidate
	flush := func() {
		if cur == nil || cur.SSID == "" {
			return
		}
		if prev, ok := bySSID[cur.SSID]; ok {
			if cur.SignalDBm > prev.SignalDBm {
				*prev = *cur
			}
			return
		}
		c := *cur
		bySSID[c.SSID] = &c
		order = append(order, c.SSID)
	}
	for _, line := range strings.Split(out, "\n") {
		if m := bssRe.FindStringSubmatch(line); m != nil {
			flush()
			cur = &Candidate{BSSID: strings.ToLower(m[1]), Portal: PortalNone}
			continue
		}
		if cur == nil {
			continue
		}
		if m := ssidRe.FindStringSubmatch(line); m != nil {
			cur.SSID = strings.TrimSpace(m[1])
			cur.ID = "ssid-" + normalizeSSID(cur.SSID)
			cur.Up = true // visible in a scan means the network is up
			lower := strings.ToLower(cur.SSID)
			switch {
			case strings.Contains(lower, "nycmesh") || strings.Contains(lower, "mesh"):
				cur.Kind = KindNYCMesh
			case strings.Contains(lower, "linknyc"):
				cur.Kind = KindLinkNYC
			default:
				cur.Kind = KindOther
			}
			continue
		}
		if m := sigRe.FindStringSubmatch(line); m != nil {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil {
				cur.SignalDBm = int(v)
			}
		}
	}
	flush()
	out2 := make([]Candidate, 0, len(order))
	for _, ssid := range order {
		out2 = append(out2, *bySSID[ssid])
	}
	return out2
}

// Attach selects an already-provisioned network in wpa_supplicant by
// SSID and waits for wpa_state=COMPLETED (up to ~15 s). It never adds
// credentials: if the SSID is not provisioned, it fails with the
// operator step. The id is the scanner's stable id ("ssid-<SSID>" with
// spaces as dashes); the match normalizes both sides, since the id
// form is lossy.
func (s *IWScanner) Attach(ctx context.Context, id string) error {
	want := normalizeSSID(strings.TrimPrefix(id, "ssid-"))
	nets, err := s.run(ctx, "wpa_cli", "-i", s.Interface, "list_networks")
	if err != nil {
		return fmt.Errorf("wpa_cli list_networks failed: %w", err)
	}
	netID, ssid := "", ""
	for _, line := range strings.Split(nets, "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) >= 2 && normalizeSSID(fields[1]) == want {
			netID, ssid = fields[0], fields[1]
			break
		}
	}
	if netID == "" {
		return fmt.Errorf("network %q is not provisioned in wpa_supplicant on %s — add a network block to /var/lib/ngpfi/secrets/wifi-client.conf (0600) and re-run", id, s.Interface)
	}
	if _, err := s.run(ctx, "wpa_cli", "-i", s.Interface, "select_network", netID); err != nil {
		return fmt.Errorf("wpa_cli select_network %s failed: %w", netID, err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		st, err := s.run(ctx, "wpa_cli", "-i", s.Interface, "status")
		if err == nil && strings.Contains(st, "wpa_state=COMPLETED") {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return fmt.Errorf("attach to %q timed out: wpa_state never reached COMPLETED", ssid)
}

func (s *IWScanner) Detach(ctx context.Context, id string) error {
	if _, err := s.run(ctx, "wpa_cli", "-i", s.Interface, "disconnect"); err != nil {
		return fmt.Errorf("wpa_cli disconnect failed: %w", err)
	}
	return nil
}

// PortalState runs the HTTP 204 connectivity check: 204 means no
// portal; anything else means a portal is intercepting traffic.
func (s *IWScanner) PortalState(ctx context.Context, id string) (PortalState, error) {
	if s.CheckPortal != nil {
		return s.CheckPortal(ctx)
	}
	return CheckPortalHTTP(ctx, nil)
}

// ClearPortal records the operator's attestation that they completed
// the portal authentication. It does NOT clear anything itself: the
// daemon re-verifies with the 204 check, and the network stays
// ineligible until the check passes.
func (s *IWScanner) ClearPortal(ctx context.Context, id string) error {
	st, err := s.PortalState(ctx, id)
	if err != nil {
		return err
	}
	if st == PortalPresent {
		return fmt.Errorf("portal still present for %q — complete the authentication in a browser first, then re-run", id)
	}
	return nil
}

// CheckPortalHTTP performs the 204 connectivity check with the given
// client (nil = default with a 5 s timeout). 204 -> none; any other
// status, redirect, or transport error that is not a portal -> error;
// a response with a body on a non-204 status -> present.
func CheckPortalHTTP(ctx context.Context, client *http.Client) (PortalState, error) {
	if client == nil {
		client = &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				// A redirect IS the portal signal: do not follow it.
				return http.ErrUseLastResponse
			},
		}
	}
	return checkPortalURLs(ctx, client, []string{PortalCheckURL, PortalCheckFallback})
}

func checkPortalURLs(ctx context.Context, client *http.Client, urls []string) (PortalState, error) {
	for _, url := range urls {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return "", err
		}
		resp, err := client.Do(req)
		if err != nil {
			continue // try the fallback URL
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusNoContent {
			return PortalNone, nil
		}
		// Any other status (redirect to a login page, 200 with a
		// portal body) means a portal is intercepting traffic.
		return PortalPresent, nil
	}
	return "", fmt.Errorf("portal check unreachable: all %d check URLs failed", len(urls))
}
