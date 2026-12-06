package mesh

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGateAdvertise(t *testing.T) {
	if !GateAdvertise(true) {
		t.Error("MBN with an uplink must advertise (gw_mode server)")
	}
	if GateAdvertise(false) {
		t.Error("MBN with no uplink must not advertise")
	}
}

func TestPruneDropsStalePeers(t *testing.T) {
	now := time.Now().UTC()
	st := &State{
		Batman: []Peer{
			{NodeID: "mbn-01", LastSeen: now.Add(-30 * time.Second)},
			{NodeID: "mbn-02", LastSeen: now.Add(-10 * time.Minute)},
		},
		Reticulum: []ReticulumPeer{
			{NodeID: "mbn-03", LastSeen: now.Add(-30 * time.Second)},
			{NodeID: "mbn-04", LastSeen: now.Add(-10 * time.Minute)},
		},
	}
	st.Prune(now, PurgeTimeout)
	if len(st.Batman) != 1 || st.Batman[0].NodeID != "mbn-01" {
		t.Errorf("BATMAN-adv prune wrong: %+v", st.Batman)
	}
	if len(st.Reticulum) != 1 || st.Reticulum[0].NodeID != "mbn-03" {
		t.Errorf("Reticulum prune wrong: %+v", st.Reticulum)
	}
}

// Node removal (Gate G3 c): a peer that stops announcing disappears
// from the table while the rest of the mesh stays connected.
func TestPruneAfterNodeRemoval(t *testing.T) {
	now := time.Now().UTC()
	st := &State{
		Batman: []Peer{
			{NodeID: "mbn-01", Transport: TransportHaLow, Direct: true, LastSeen: now},
			{NodeID: "mbn-02", Transport: TransportHaLow, Direct: true, LastSeen: now.Add(-6 * time.Second)},
			{NodeID: "mbn-03", Transport: TransportHaLow, Direct: true, LastSeen: now},
		},
	}
	// The sim purges on a 5 s OGM window: mbn-02 unheard for 6 s is gone.
	st.Prune(now, 5*time.Second)
	if len(st.Batman) != 2 {
		t.Fatalf("expected 2 peers after removal, got %d: %+v", len(st.Batman), st.Batman)
	}
	for _, p := range st.Batman {
		if p.NodeID == "mbn-02" {
			t.Error("removed node mbn-02 is still in the peer table")
		}
	}
}

func TestPeersMergeDedupes(t *testing.T) {
	now := time.Now().UTC()
	st := &State{
		Batman: []Peer{
			{NodeID: "mbn-01", Transport: TransportHaLow, TQ: 255, Direct: true, LastSeen: now},
		},
		Reticulum: []ReticulumPeer{
			{NodeID: "mbn-01", Hash: "aabbcc", Transport: TransportLoRa, LastSeen: now},
			{NodeID: "mbn-02", Hash: "ddeeff", Transport: TransportLoRa, LastSeen: now},
		},
	}
	peers := st.Peers()
	if len(peers) != 2 {
		t.Fatalf("expected 2 merged peers, got %d: %+v", len(peers), peers)
	}
	// mbn-01 appears once, with the BATMAN-adv row (TQ / next-hop).
	if peers[0].NodeID != "mbn-01" || peers[0].Source != "batman" || peers[0].TQ != 255 {
		t.Errorf("mbn-01 merged row wrong: %+v", peers[0])
	}
	if peers[1].NodeID != "mbn-02" || peers[1].Source != "reticulum" {
		t.Errorf("mbn-02 reticulum-only row wrong: %+v", peers[1])
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC().Truncate(time.Second)
	st := &State{
		Observer:  "mbn-01",
		UpdatedAt: now,
		Batman: []Peer{
			{NodeID: "mbn-02", Transport: TransportHaLow, NextHop: "mbn-02", TQ: 255, Direct: true, LastSeen: now},
			{NodeID: "mbn-03", Transport: TransportLoRa, NextHop: "mbn-02", TQ: 201, Hops: 1, LastSeen: now},
		},
	}
	if err := Save(dir, st); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	if err := SaveReticulumPeers(dir, []ReticulumPeer{
		{NodeID: "mbn-02", Hash: "00112233445566778899aabbccddeeff", Transport: TransportLoRa, LastSeen: now},
	}); err != nil {
		t.Fatalf("SaveReticulumPeers failed: %v", err)
	}
	loaded, err := Load(dir)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if loaded.Observer != "mbn-01" || len(loaded.Batman) != 2 || len(loaded.Reticulum) != 1 {
		t.Fatalf("round trip wrong: %+v", loaded)
	}
	if loaded.Batman[1].Transport != TransportLoRa || loaded.Batman[1].TQ != 201 {
		t.Errorf("LoRa fallback row wrong: %+v", loaded.Batman[1])
	}
	// Corrupt state must fail loudly, never silently empty.
	if err := os.WriteFile(filepath.Join(dir, "mesh-peers.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Error("corrupt mesh-peers.json must fail Load")
	}
}

func TestLoadReticulumOnly(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC().Truncate(time.Second)
	// No mesh-peers.json at all: a Reticulum-only state dir still
	// yields a table (the handshake test's shape).
	if err := SaveReticulumPeers(dir, []ReticulumPeer{
		{NodeID: "mbn-02", Hash: "00112233445566778899aabbccddeeff", Transport: TransportLoRa, LastSeen: now},
	}); err != nil {
		t.Fatalf("SaveReticulumPeers failed: %v", err)
	}
	loaded, err := Load(dir)
	if err != nil {
		t.Fatalf("Load of a reticulum-only dir failed: %v", err)
	}
	peers := loaded.Peers()
	if len(peers) != 1 || peers[0].NodeID != "mbn-02" || peers[0].Source != "reticulum" {
		t.Fatalf("reticulum-only peers wrong: %+v", peers)
	}
	// Neither file: no state at all.
	empty := t.TempDir()
	if _, err := Load(empty); err != ErrNoMeshState {
		t.Errorf("empty dir must return ErrNoMeshState, got %v", err)
	}
}

func TestParseBatctlOriginators(t *testing.T) {
	out := `[B.A.T.M.A.N. adv 2023.0, MainIF/MAC: halow0/aa:bb:cc:dd:ee:00 (bat0/aa:bb:cc:dd:ee:ff BATMAN_IV)]
  Originator          last-seen  TQ   Next hop  [outgoingIF]
* aa:bb:cc:dd:ee:01    0.680s   255  aa:bb:cc:dd:ee:01  [  halow0]
  aa:bb:cc:dd:ee:02    1.200s   201  aa:bb:cc:dd:ee:01  [  halow0]
`
	peers, err := ParseBatctlOriginators(out)
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if len(peers) != 2 {
		t.Fatalf("expected 2 peers, got %d", len(peers))
	}
	if peers[0].NodeID != "aa:bb:cc:dd:ee:01" || !peers[0].Direct || peers[0].TQ != 255 {
		t.Errorf("direct peer wrong: %+v", peers[0])
	}
	if peers[1].NodeID != "aa:bb:cc:dd:ee:02" || peers[1].Direct || peers[1].TQ != 201 {
		t.Errorf("forwarded peer wrong: %+v", peers[1])
	}
	if peers[1].NextHop != "aa:bb:cc:dd:ee:01" {
		t.Errorf("forwarded peer next-hop wrong: %q", peers[1].NextHop)
	}
	if _, err := ParseBatctlOriginators("no originators here\n"); err == nil {
		t.Error("empty batctl output must fail parsing")
	}
}
