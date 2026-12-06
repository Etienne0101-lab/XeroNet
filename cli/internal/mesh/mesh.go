// Package mesh is the Phase 3 peer-table plane: BATMAN-adv originators
// plus Reticulum transport peers, read from the mesh state the sim /
// mesh collector maintains, with a live `batctl o` fallback on real
// hardware.
//
// Sources, in order (first one that yields a table wins):
//  1. <state-dir>/mesh-peers.json — written by sim/mesh-simulator (or a
//     mesh collector on real hardware). BATMAN-adv section.
//  2. <state-dir>/reticulum-peers.json — written by a real RNS observer
//     (tests/e2e/reticulum_node.py --observe, or rnsd on a live node).
//     Merged into the same table as source=reticulum.
//  3. Live `batctl o` output, parsed, when no state file exists and
//     batctl is on PATH (real BATMAN-adv hardware path).
//
// A peer is a node the mesh can currently reach. Entries older than the
// purge timeout are dropped at read time (the sim also prunes before
// writing, so a removed node disappears from `ngpfi mesh peers` as soon
// as the sim's purge window passes it).
//
// No crypto lives here: identities belong to Reticulum (rnid/rnsd) and
// are handled by the installer; this package only ever carries public
// destination hashes.
package mesh

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// PurgeTimeout is how long a peer may go unheard from before `mesh
// peers` drops it. The mesh sim uses a 5 s OGM purge window and prunes
// before writing; the CLI window is deliberately generous (2 min) so a
// slow LoRa transport (up to 30 s per packet in the real profile) never
// makes a live peer flicker out of the table between sim writes.
const PurgeTimeout = 2 * time.Minute

// Transports a peer can be reached over.
const (
	TransportHaLow = "halow"
	TransportLoRa  = "lora"
	TransportWiFi  = "wifi"
)

// Peer is one reachable mesh node.
type Peer struct {
	NodeID    string    `json:"node_id"`
	Transport string    `json:"transport"` // halow | lora | wifi
	NextHop   string    `json:"next_hop"`
	TQ        int       `json:"tq"`   // BATMAN-adv transmit quality, 0-255 (0 = unknown / Reticulum-only)
	Hops      int       `json:"hops"` // 0 = direct neighbour
	Direct    bool      `json:"direct"`
	Gateway   bool      `json:"gateway_advertised"` // peer advertises Internet reachability (batctl gw_mode server)
	Source    string    `json:"source"`             // batman | reticulum
	LastSeen  time.Time `json:"last_seen"`
}

// ReticulumPeer is one peer learned from a real RNS announce.
type ReticulumPeer struct {
	NodeID    string    `json:"node_id"`
	Hash      string    `json:"hash"` // destination hash, hex (public)
	Transport string    `json:"transport"`
	LastSeen  time.Time `json:"last_seen"`
}

// State is the on-disk mesh state (mesh-peers.json).
type State struct {
	Observer  string          `json:"observer"`
	UpdatedAt time.Time       `json:"updated_at"`
	Batman    []Peer          `json:"batman"`
	Reticulum []ReticulumPeer `json:"reticulum"`
}

// ErrNoMeshState is returned by Load when no mesh state file exists
// and no live `batctl o` table is available — "no mesh known", not a
// corrupt-state error. Callers report it as degraded (exit 4), while a
// corrupt file is a generic error (exit 1).
var ErrNoMeshState = fmt.Errorf("no mesh peers known — run on a provisioned MBN (mesh + overlay land in Phase 3)")

// Load reads the mesh state from stateDir, merging the BATMAN-adv table
// (mesh-peers.json) with the Reticulum table (reticulum-peers.json,
// optional). A missing mesh-peers.json falls back to live `batctl o`
// output when batctl exists; otherwise it returns ErrNoMeshState.
func Load(stateDir string) (*State, error) {
	st := &State{Observer: "local", UpdatedAt: time.Now().UTC()}
	data, err := os.ReadFile(filepath.Join(stateDir, "mesh-peers.json"))
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("cannot read mesh peers state: %w", err)
		}
		// No BATMAN-adv state file: try the live `batctl o` table on
		// real hardware.
		if peers, berr := LiveBatctlPeers(); berr == nil && len(peers) > 0 {
			st.Batman = peers
		}
	} else {
		if err := json.Unmarshal(data, st); err != nil {
			return nil, fmt.Errorf("corrupt mesh peers state: %w", err)
		}
	}
	// Reticulum peers are a separate file (written by the RNS observer)
	// so a BATMAN-adv-only deployment never has to fake them — and a
	// Reticulum-only state dir still yields a table.
	if rdata, rerr := os.ReadFile(filepath.Join(stateDir, "reticulum-peers.json")); rerr == nil {
		var rpeers []ReticulumPeer
		if err := json.Unmarshal(rdata, &rpeers); err != nil {
			return nil, fmt.Errorf("corrupt reticulum peers state: %w", err)
		}
		st.Reticulum = rpeers
	}
	if len(st.Batman) == 0 && len(st.Reticulum) == 0 {
		return nil, ErrNoMeshState
	}
	return st, nil
}

// Save writes state atomically (tmp + rename) so a concurrent `mesh
// peers` read never sees a half-written file.
func Save(stateDir string, st *State) error {
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(stateDir, ".mesh-peers.json.tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(stateDir, "mesh-peers.json"))
}

// SaveReticulumPeers writes the Reticulum peer list atomically.
func SaveReticulumPeers(stateDir string, peers []ReticulumPeer) error {
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(peers, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(stateDir, ".reticulum-peers.json.tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(stateDir, "reticulum-peers.json"))
}

// Prune drops peers not heard from within timeout (BATMAN-adv OGM purge
// semantics: a peer that stops announcing disappears). Reticulum peers
// are pruned on the same window — the observer re-announces, so a live
// peer is always refreshed well inside it.
func (s *State) Prune(now time.Time, timeout time.Duration) {
	keep := s.Batman[:0]
	for _, p := range s.Batman {
		if now.Sub(p.LastSeen) <= timeout {
			keep = append(keep, p)
		}
	}
	s.Batman = keep
	rkeep := s.Reticulum[:0]
	for _, p := range s.Reticulum {
		if now.Sub(p.LastSeen) <= timeout {
			rkeep = append(rkeep, p)
		}
	}
	s.Reticulum = rkeep
}

// Peers returns the merged, sorted peer table: BATMAN-adv peers first
// (by node id), then Reticulum-only peers (by node id). A node present
// in both tables appears once, with the BATMAN-adv row (it carries TQ /
// next-hop); the Reticulum row is kept only when the node is not in the
// BATMAN-adv table.
func (s *State) Peers() []Peer {
	byID := map[string]Peer{}
	for _, p := range s.Batman {
		p.Source = "batman"
		byID[p.NodeID] = p
	}
	for _, r := range s.Reticulum {
		if _, ok := byID[r.NodeID]; ok {
			continue
		}
		byID[r.NodeID] = Peer{
			NodeID: r.NodeID, Transport: r.Transport, Source: "reticulum",
			LastSeen: r.LastSeen,
		}
	}
	out := make([]Peer, 0, len(byID))
	for _, p := range byID {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Source != out[j].Source {
			return out[i].Source < out[j].Source
		}
		return out[i].NodeID < out[j].NodeID
	})
	return out
}

// GateAdvertise reports whether an MBN advertises Internet reachability
// to the mesh (BATMAN-adv gw_mode server). Rule (spec §5, ADR-014): any
// MBN with an uplink advertises; an MBN with no uplink runs gw_mode off
// and never claims to be a gate.
func GateAdvertise(hasUplink bool) bool { return hasUplink }

// batctlLine matches one `batctl o` originator row:
//
//	[*] <originator-mac> <last-seen>s <tq> <next-hop-mac> [<outgoing-if>]
//
// The leading `*` marks the best next hop (BATMAN-adv prints it on the
// selected row). Header lines ("[B.A.T.M.A.N. adv ...]", column titles)
// do not match.
var batctlLine = regexp.MustCompile(`^\*?\s*([0-9a-fA-F:]{17})\s+([0-9.]+)s\s+(\d+)\s+([0-9a-fA-F:]{17})\s+\[\s*([^\]]+)\]`)

// ParseBatctlOriginators parses `batctl o` output into peers. On real
// hardware a peer is identified by its BATMAN-adv originator MAC — the
// node-id mapping lives in the controller inventory (Phase 5); the sim
// path uses node ids directly, so the two are never confused.
func ParseBatctlOriginators(output string) ([]Peer, error) {
	var peers []Peer
	for _, line := range strings.Split(output, "\n") {
		m := batctlLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		tq, err := strconv.Atoi(m[3])
		if err != nil {
			return nil, fmt.Errorf("batctl: bad TQ %q: %w", m[3], err)
		}
		seen, err := strconv.ParseFloat(m[2], 64)
		if err != nil {
			return nil, fmt.Errorf("batctl: bad last-seen %q: %w", m[2], err)
		}
		peers = append(peers, Peer{
			NodeID:    strings.ToLower(m[1]),
			Transport: TransportHaLow,
			NextHop:   strings.ToLower(m[4]),
			TQ:        tq,
			Hops:      0,
			Direct:    strings.EqualFold(m[1], m[4]),
			Source:    "batman",
			LastSeen:  time.Now().UTC().Add(-time.Duration(seen * float64(time.Second))),
		})
	}
	if len(peers) == 0 {
		return nil, fmt.Errorf("batctl: no originator rows parsed (empty mesh or unexpected output format)")
	}
	return peers, nil
}

// LiveBatctlPeers runs `batctl o` and parses it. It is the real-hardware
// path; the sim path never calls it (the sim writes mesh-peers.json).
func LiveBatctlPeers() ([]Peer, error) {
	batctl, err := exec.LookPath("batctl")
	if err != nil {
		return nil, fmt.Errorf("batctl not found: %w", err)
	}
	out, err := exec.Command(batctl, "o").Output()
	if err != nil {
		return nil, fmt.Errorf("batctl o failed: %w", err)
	}
	return ParseBatctlOriginators(string(out))
}
