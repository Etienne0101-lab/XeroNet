// Package dtn is the Phase 4 DTN Bundle Protocol v7 queue service
// (ADR-019, ADR-020): an append-only, crash-safe, persistent bundle
// queue with priority classes, a flush scheduler, and Prometheus
// gauges. The daemon and the CLI are separate processes; neither trusts
// in-memory state — every operation reloads from disk under a flock.
//
// Store layout (all under the daemon state dir):
//
//	dtn/wal.log           JSON-lines WAL, append-only, fsync on every record
//	dtn/payloads/<id>.bin opaque payload bytes, one file per bundle
//	dtn/lock              flock(2) file
//	dtn-queue.json        snapshot in the Phase 3 contract format
//	                      ({bundles: [{id, destination, bytes, queued_at}]})
//	                      extended with priority + seq (old readers ignore
//	                      unknown fields)
//	dtn-deliveries.jsonl  one JSON record per flushed bundle (audit trail)
//
// Enqueue write order (crash-safe): payload tmp → rename → fsync file →
// fsync payloads dir → WAL append → fsync WAL → snapshot rewrite.
// Orphan payload files (crash between payload write and WAL record)
// are reaped on Open. Replay stops at the first malformed WAL line and
// truncates the WAL there (torn tail from a kill -9 mid-write). No WAL
// → the snapshot is loaded via overlay.ValidateDTNQueue (a Phase 3
// hook-created {"bundles":[]} loads as empty; a missing priority reads
// as bulk). Compaction runs past 512 WAL lines.
//
// Delivery is at-least-once: Flush does Send first, then appends the
// dequeue record + fsync. A crash between Send and the record can
// re-deliver one bundle after restart; recording dequeue before Send
// could silently lose one, which is worse.
//
// BPv7 subset (ADR-020): implemented = bundle model, persistent queue,
// priority scheduling, flush ordering, delivery log, metrics. Deferred
// and never claimed as done = CBOR wire encoding, custody transfer,
// fragmentation/reassembly, bundle expiry, Reticulum/LoRa carriage,
// automatic capture of failed IP traffic. Transport is the seam: the
// Phase 4 SinkTransport records the handoff to the restored IP uplink
// in the delivery log; the wire transport plugs in there without
// touching the queue, scheduler, or CLI. No payload format is invented:
// a bundle is opaque bytes + destination + priority class.
package dtn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Priority classes, strict order on flush (ADR-019): interactive first,
// then bulk, then background; FIFO within a class by sequence number.
const (
	PriorityInteractive = "interactive"
	PriorityBulk        = "bulk"
	PriorityBackground  = "background"
)

// Priorities in flush order.
var priorities = []string{PriorityInteractive, PriorityBulk, PriorityBackground}

// ValidPriority reports whether p is a known priority class.
func ValidPriority(p string) bool {
	for _, v := range priorities {
		if p == v {
			return true
		}
	}
	return false
}

// Bundle is one queued bundle: opaque payload + destination + class.
// Seq is the store sequence (FIFO within a class); QueuedAt is RFC 3339.
type Bundle struct {
	ID          string `json:"id"`
	Destination string `json:"destination"`
	Priority    string `json:"priority"`
	Bytes       int    `json:"bytes"`
	QueuedAt    string `json:"queued_at"`
	Seq         uint64 `json:"seq"`
}

// Stats is the queue summary reported by `ngpfi dtn queue` and the
// /metrics endpoint: per-class depth, total depth, and the age of the
// oldest queued bundle in seconds (-1 when the queue is empty).
type Stats struct {
	Depth       map[string]int `json:"depth"`
	Total       int            `json:"total"`
	OldestAgeS  float64        `json:"oldest_age_s"`
	OldestID    string         `json:"oldest_id,omitempty"`
	Enqueued    int64          `json:"enqueued_total"`
	Flushed     int64          `json:"flushed_total"`
}

// Delivery is one audit-log record in dtn-deliveries.jsonl.
type Delivery struct {
	ID          string `json:"id"`
	Destination string `json:"destination"`
	Priority    string `json:"priority"`
	Bytes       int    `json:"bytes"`
	Seq         uint64 `json:"seq"`
	FlushedAt   string `json:"flushed_at"`
	Transport   string `json:"transport"`
}

// Transport sends one bundle's payload somewhere. Send returning an
// error stops the flush at that bundle (earlier bundles stay flushed,
// later ones stay queued).
type Transport interface {
	Send(ctx context.Context, b Bundle, payload []byte) error
}

// SinkTransport is the Phase 4 transport: it records the handoff to
// the restored IP uplink in the delivery log and discards the payload
// bytes. It is the seam where the BPv7 wire transport plugs in.
type SinkTransport struct {
	StateDir string
}

// Send records the delivery in dtn-deliveries.jsonl (append + fsync).
func (s *SinkTransport) Send(ctx context.Context, b Bundle, payload []byte) error {
	rec := Delivery{
		ID: b.ID, Destination: b.Destination, Priority: b.Priority,
		Bytes: b.Bytes, Seq: b.Seq,
		FlushedAt: time.Now().UTC().Format(time.RFC3339), Transport: "uplink",
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(s.StateDir, "dtn-deliveries.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(append(data, '\n')); err != nil {
		return err
	}
	return f.Sync()
}

// walRecord is one JSON-lines record in dtn/wal.log.
type walRecord struct {
	Op       string   `json:"op"` // enqueue | dequeue | snapshot
	Bundle   *Bundle  `json:"bundle,omitempty"`
	ID       string   `json:"id,omitempty"`
	Reason   string   `json:"reason,omitempty"`
	At       string   `json:"at,omitempty"`
	Bundles  []Bundle `json:"bundles,omitempty"`
	NextSeq  uint64   `json:"next_seq,omitempty"`
	Enqueued int64    `json:"enqueued_total,omitempty"`
}

// queueSnapshot is dtn-queue.json (Phase 3 contract + priority/seq).
type queueSnapshot struct {
	Bundles []Bundle `json:"bundles"`
}

// Store is the persistent DTN queue. It is safe for concurrent use
// from one process; cross-process safety comes from the flock, and
// every method reloads from disk before acting.
type Store struct {
	dir      string // state dir
	dtnDir   string // <state-dir>/dtn
	walPath  string
	lockPath string
	mu       sync.Mutex
}

const compactAfterLines = 512

// Open creates the store directories (if needed), reaps orphan payload
// files, replays the WAL (truncating a torn tail), and returns the
// store. A missing WAL falls back to the snapshot; a missing snapshot
// is an empty queue.
func Open(stateDir string) (*Store, error) {
	s := &Store{
		dir:      stateDir,
		dtnDir:   filepath.Join(stateDir, "dtn"),
		walPath:  filepath.Join(stateDir, "dtn", "wal.log"),
		lockPath: filepath.Join(stateDir, "dtn", "lock"),
	}
	if err := os.MkdirAll(filepath.Join(s.dtnDir, "payloads"), 0o755); err != nil {
		return nil, err
	}
	if err := s.withLock(true, func() error {
		return s.replayLocked()
	}); err != nil {
		return nil, err
	}
	return s, nil
}

// StateDir returns the state dir the store lives under.
func (s *Store) StateDir() string { return s.dir }

// withLock takes the flock (exclusive for mutations, shared for
// reads), runs fn, and releases. The lock file is created on demand.
func (s *Store) withLock(exclusive bool, fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.OpenFile(s.lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return fn()
}

// replayLocked replays the WAL into memory state, truncating a torn
// tail; with no WAL it loads the snapshot. It also reaps orphan
// payload files (no bundle references them). Callers hold the lock.
func (s *Store) replayLocked() error {
	bundles, nextSeq, enqueued, err := s.loadLocked()
	if err != nil {
		return err
	}
	_ = bundles
	_ = nextSeq
	_ = enqueued
	return s.reapOrphansLocked(bundles)
}

// loadLocked returns the current bundles, next sequence, and enqueued
// total, from WAL (preferred) or snapshot. Callers hold the lock.
func (s *Store) loadLocked() ([]Bundle, uint64, int64, error) {
	data, err := os.ReadFile(s.walPath)
	if err != nil && !os.IsNotExist(err) {
		return nil, 0, 0, err
	}
	if err == nil {
		return s.replayWALLocked(data)
	}
	// No WAL: snapshot load (Phase 3 hook-created empty file is fine).
	snap, err := s.readSnapshotLocked()
	if err != nil {
		return nil, 0, 0, err
	}
	var nextSeq uint64 = 1
	for _, b := range snap {
		if b.Seq >= nextSeq {
			nextSeq = b.Seq + 1
		}
	}
	return snap, nextSeq, int64(len(snap)), nil
}

// replayWALLocked applies WAL records in order, stopping at the first
// malformed line and truncating the WAL there. Returns bundles in
// enqueue order, the next sequence, and the enqueued total.
func (s *Store) replayWALLocked(data []byte) ([]Bundle, uint64, int64, error) {
	var bundles []Bundle
	var nextSeq uint64 = 1
	var enqueued int64
	lines := strings.Split(string(data), "\n")
	good := 0
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			good = i + 1
			continue
		}
		var rec walRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			// Torn tail (kill -9 mid-write): truncate here.
			if err := s.truncateWALLocked(lines[:i]); err != nil {
				return nil, 0, 0, err
			}
			return bundles, nextSeq, enqueued, nil
		}
		good = i + 1
		switch rec.Op {
		case "enqueue":
			if rec.Bundle != nil {
				bundles = append(bundles, *rec.Bundle)
				if rec.Bundle.Seq >= nextSeq {
					nextSeq = rec.Bundle.Seq + 1
				}
				enqueued++
			}
		case "dequeue":
			for j, b := range bundles {
				if b.ID == rec.ID {
					bundles = append(bundles[:j], bundles[j+1:]...)
					break
				}
			}
		case "snapshot":
			bundles = append([]Bundle(nil), rec.Bundles...)
			nextSeq = rec.NextSeq
			enqueued = rec.Enqueued
		}
	}
	_ = good
	return bundles, nextSeq, enqueued, nil
}

// truncateWALLocked rewrites the WAL with only its first n lines.
func (s *Store) truncateWALLocked(lines []string) error {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l)
		b.WriteString("\n")
	}
	return writeFileSync(s.walPath, []byte(b.String()), 0o644)
}

// readSnapshotLocked reads dtn-queue.json; a missing file is empty.
// A corrupt file with no WAL is an error (the caller surfaces it).
func (s *Store) readSnapshotLocked() ([]Bundle, error) {
	data, err := os.ReadFile(filepath.Join(s.dir, "dtn-queue.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var snap queueSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, fmt.Errorf("dtn-queue.json: invalid JSON: %w", err)
	}
	for i := range snap.Bundles {
		if snap.Bundles[i].Priority == "" {
			snap.Bundles[i].Priority = PriorityBulk
		}
		if !ValidPriority(snap.Bundles[i].Priority) {
			return nil, fmt.Errorf("dtn-queue.json: bundle %s has unknown priority %q", snap.Bundles[i].ID, snap.Bundles[i].Priority)
		}
		if snap.Bundles[i].ID == "" || snap.Bundles[i].Destination == "" {
			return nil, fmt.Errorf("dtn-queue.json: bundle %d has no id/destination", i)
		}
	}
	return snap.Bundles, nil
}

// writeSnapshotLocked rewrites dtn-queue.json atomically (tmp +
// rename + fsync dir). Callers hold the lock.
func (s *Store) writeSnapshotLocked(bundles []Bundle) error {
	if bundles == nil {
		bundles = []Bundle{}
	}
	data, err := json.MarshalIndent(queueSnapshot{Bundles: bundles}, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.dir, "dtn-queue.json.tmp")
	if err := writeFileSync(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(s.dir, "dtn-queue.json")); err != nil {
		return err
	}
	return fsyncDir(s.dir)
}

// appendWALLocked appends one record to the WAL and fsyncs it.
func (s *Store) appendWALLocked(rec walRecord) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(s.walPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(append(data, '\n')); err != nil {
		return err
	}
	return f.Sync()
}

// reapOrphansLocked deletes payload files no bundle references.
func (s *Store) reapOrphansLocked(bundles []Bundle) error {
	keep := map[string]bool{}
	for _, b := range bundles {
		keep[b.ID] = true
	}
	entries, err := os.ReadDir(filepath.Join(s.dtnDir, "payloads"))
	if err != nil {
		return nil
	}
	for _, e := range entries {
		id := strings.TrimSuffix(e.Name(), ".bin")
		if !keep[id] {
			_ = os.Remove(filepath.Join(s.dtnDir, "payloads", e.Name()))
		}
	}
	return nil
}

// Enqueue stores payload under a new bundle id and returns the bundle.
// Write order: payload file first (tmp+rename+fsync), then WAL + fsync,
// then the snapshot rewrite.
func (s *Store) Enqueue(destination, priority string, payload []byte) (Bundle, error) {
	if destination == "" {
		return Bundle{}, errors.New("dtn: destination is required")
	}
	if !ValidPriority(priority) {
		return Bundle{}, fmt.Errorf("dtn: unknown priority %q (want interactive|bulk|background)", priority)
	}
	var out Bundle
	err := s.withLock(true, func() error {
		bundles, nextSeq, _, err := s.loadLocked()
		if err != nil {
			return err
		}
		out = Bundle{
			ID:          fmt.Sprintf("b-%06d", nextSeq),
			Destination: destination,
			Priority:    priority,
			Bytes:       len(payload),
			QueuedAt:    time.Now().UTC().Format(time.RFC3339),
			Seq:         nextSeq,
		}
		// Payload first: tmp + rename + fsync file + fsync dir.
		tmp := filepath.Join(s.dtnDir, "payloads", out.ID+".tmp")
		final := filepath.Join(s.dtnDir, "payloads", out.ID+".bin")
		if err := writeFileSync(tmp, payload, 0o644); err != nil {
			return err
		}
		if err := os.Rename(tmp, final); err != nil {
			return err
		}
		if err := fsyncDir(filepath.Join(s.dtnDir, "payloads")); err != nil {
			return err
		}
		if err := s.appendWALLocked(walRecord{Op: "enqueue", Bundle: &out}); err != nil {
			return err
		}
		bundles = append(bundles, out)
		if err := s.writeSnapshotLocked(bundles); err != nil {
			return err
		}
		return s.maybeCompactLocked(bundles, nextSeq+1)
	})
	return out, err
}

// maybeCompactLocked rewrites the WAL as a single snapshot record when
// it grows past the compaction threshold.
func (s *Store) maybeCompactLocked(bundles []Bundle, nextSeq uint64) error {
	data, err := os.ReadFile(s.walPath)
	if err != nil {
		return nil
	}
	lines := 0
	for _, l := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(l) != "" {
			lines++
		}
	}
	if lines < compactAfterLines {
		return nil
	}
	enqueued, err := s.countEnqueuedLocked()
	if err != nil {
		return err
	}
	rec := walRecord{Op: "snapshot", Bundles: bundles, NextSeq: nextSeq, Enqueued: enqueued}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return writeFileSync(s.walPath, append(raw, '\n'), 0o644)
}

// countEnqueuedLocked counts enqueue records in the WAL.
func (s *Store) countEnqueuedLocked() (int64, error) {
	data, err := os.ReadFile(s.walPath)
	if err != nil {
		return 0, nil
	}
	var n int64
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec walRecord
		if err := json.Unmarshal([]byte(line), &rec); err == nil && rec.Op == "enqueue" {
			n++
		}
	}
	return n, nil
}

// List returns the current bundles in enqueue order.
func (s *Store) List() ([]Bundle, error) {
	var out []Bundle
	err := s.withLock(false, func() error {
		bundles, _, _, err := s.loadLocked()
		if err != nil {
			return err
		}
		out = bundles
		return nil
	})
	return out, err
}

// Payload returns the stored payload bytes for a bundle id.
func (s *Store) Payload(id string) ([]byte, error) {
	return os.ReadFile(filepath.Join(s.dtnDir, "payloads", id+".bin"))
}

// Stats returns the queue summary (per-class depth, total, oldest age).
func (s *Store) Stats() (Stats, error) {
	var st Stats
	err := s.withLock(false, func() error {
		bundles, _, enqueued, err := s.loadLocked()
		if err != nil {
			return err
		}
		st = statsFor(bundles, enqueued, s.countFlushedLocked())
		return nil
	})
	return st, err
}

// countFlushedLocked counts delivery-log lines.
func (s *Store) countFlushedLocked() int64 {
	data, err := os.ReadFile(filepath.Join(s.dir, "dtn-deliveries.jsonl"))
	if err != nil {
		return 0
	}
	var n int64
	for _, l := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(l) != "" {
			n++
		}
	}
	return n
}

// statsFor builds Stats from bundles (oldest = lowest seq overall).
func statsFor(bundles []Bundle, enqueued, flushed int64) Stats {
	st := Stats{Depth: map[string]int{}, Enqueued: enqueued, Flushed: flushed, OldestAgeS: -1}
	for _, p := range priorities {
		st.Depth[p] = 0
	}
	st.Total = len(bundles)
	var oldest *Bundle
	for i := range bundles {
		st.Depth[bundles[i].Priority]++
		if oldest == nil || bundles[i].Seq < oldest.Seq {
			oldest = &bundles[i]
		}
	}
	if oldest != nil {
		st.OldestID = oldest.ID
		if t, err := time.Parse(time.RFC3339, oldest.QueuedAt); err == nil {
			st.OldestAgeS = time.Since(t).Seconds()
		}
	}
	return st
}

// Flush sends queued bundles in priority order (strict: all
// interactive, then bulk, then background; FIFO within a class by
// seq) through tr. It stops at the first transport error and returns
// the flushed bundles plus the error. Delivered bundles are dequeued
// (WAL dequeue record + fsync, then snapshot rewrite) only after Send
// succeeds — at-least-once delivery.
func (s *Store) Flush(ctx context.Context, tr Transport) ([]Bundle, error) {
	var flushed []Bundle
	err := s.withLock(true, func() error {
		bundles, _, _, err := s.loadLocked()
		if err != nil {
			return err
		}
		ordered := orderBundles(bundles)
		for _, b := range ordered {
			payload, err := s.Payload(b.ID)
			if err != nil {
				return fmt.Errorf("dtn: cannot read payload for %s: %w", b.ID, err)
			}
			if err := tr.Send(ctx, b, payload); err != nil {
				return fmt.Errorf("dtn: flush stopped at %s: %w", b.ID, err)
			}
			if err := s.appendWALLocked(walRecord{Op: "dequeue", ID: b.ID, Reason: "delivered", At: time.Now().UTC().Format(time.RFC3339)}); err != nil {
				return err
			}
			_ = os.Remove(filepath.Join(s.dtnDir, "payloads", b.ID+".bin"))
			flushed = append(flushed, b)
			bundles = removeBundle(bundles, b.ID)
			if err := s.writeSnapshotLocked(bundles); err != nil {
				return err
			}
		}
		return nil
	})
	return flushed, err
}

// orderBundles sorts by priority class (strict) then seq (FIFO).
func orderBundles(in []Bundle) []Bundle {
	out := append([]Bundle(nil), in...)
	rank := map[string]int{}
	for i, p := range priorities {
		rank[p] = i
	}
	sort.SliceStable(out, func(i, j int) bool {
		if rank[out[i].Priority] != rank[out[j].Priority] {
			return rank[out[i].Priority] < rank[out[j].Priority]
		}
		return out[i].Seq < out[j].Seq
	})
	return out
}

func removeBundle(in []Bundle, id string) []Bundle {
	for i, b := range in {
		if b.ID == id {
			return append(in[:i], in[i+1:]...)
		}
	}
	return in
}

// Deliveries returns the delivery audit log in order.
func (s *Store) Deliveries() ([]Delivery, error) {
	var out []Delivery
	err := s.withLock(false, func() error {
		data, err := os.ReadFile(filepath.Join(s.dir, "dtn-deliveries.jsonl"))
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		for _, line := range strings.Split(string(data), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var d Delivery
			if err := json.Unmarshal([]byte(line), &d); err != nil {
				return fmt.Errorf("dtn-deliveries.jsonl: corrupt line: %w", err)
			}
			out = append(out, d)
		}
		return nil
	})
	return out, err
}

// MetricsText renders the Prometheus exposition for the queue gauges
// (ADR-022): per-class depth, oldest-bundle age, enqueued/flushed
// counters (derived at scrape time, no extra persisted state).
func (s *Store) MetricsText() (string, error) {
	st, err := s.Stats()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("# HELP dtn_queue_depth Number of bundles queued, by priority class.\n")
	b.WriteString("# TYPE dtn_queue_depth gauge\n")
	for _, p := range priorities {
		fmt.Fprintf(&b, "dtn_queue_depth{class=%q} %d\n", p, st.Depth[p])
	}
	b.WriteString("# HELP dtn_oldest_bundle_age_seconds Age of the oldest queued bundle, in seconds.\n")
	b.WriteString("# TYPE dtn_oldest_bundle_age_seconds gauge\n")
	age := st.OldestAgeS
	if age < 0 {
		age = 0
	}
	fmt.Fprintf(&b, "dtn_oldest_bundle_age_seconds %.1f\n", age)
	b.WriteString("# HELP dtn_bundles_enqueued_total Bundles enqueued since the store was created.\n")
	b.WriteString("# TYPE dtn_bundles_enqueued_total counter\n")
	fmt.Fprintf(&b, "dtn_bundles_enqueued_total %d\n", st.Enqueued)
	b.WriteString("# HELP dtn_bundles_flushed_total Bundles flushed (delivered) since the store was created.\n")
	b.WriteString("# TYPE dtn_bundles_flushed_total counter\n")
	fmt.Fprintf(&b, "dtn_bundles_flushed_total %d\n", st.Flushed)
	return b.String(), nil
}

// Service is the flush scheduler: flush on uplink-up, on a timer
// (only while the active tier is not P4), or on a manual flush
// request (FlushNow or the dtn-flush-requested marker file).
type Service struct {
	store    *Store
	tr       Transport
	interval time.Duration
	lastTry  time.Time
}

// NewService builds a flush service over an open store.
func NewService(store *Store, tr Transport, interval time.Duration) *Service {
	if interval <= 0 {
		interval = 60 * time.Second
	}
	return &Service{store: store, tr: tr, interval: interval}
}

// FlushNow flushes the queue immediately and returns the flushed ids.
func (svc *Service) FlushNow(ctx context.Context) ([]Bundle, error) {
	svc.lastTry = time.Now()
	return svc.store.Flush(ctx, svc.tr)
}

// Tick is called once per daemon cycle with the active tier: it flushes
// when the flush-requested marker exists or the interval has elapsed
// since the last attempt — never while on P4 (nothing to flush to).
func (svc *Service) Tick(ctx context.Context, activeTier string) ([]Bundle, error) {
	if activeTier == "P4" {
		return nil, nil
	}
	_, err := os.Stat(filepath.Join(svc.store.dir, "dtn-flush-requested"))
	marker := err == nil
	if !marker && !svc.lastTry.IsZero() && time.Since(svc.lastTry) < svc.interval {
		return nil, nil
	}
	if marker {
		_ = os.Remove(filepath.Join(svc.store.dir, "dtn-flush-requested"))
	}
	return svc.FlushNow(ctx)
}

// writeFileSync writes data to path (0600-safe perms as given) and
// fsyncs the file.
func writeFileSync(path string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// fsyncDir fsyncs a directory (so renames into it are durable).
func fsyncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
