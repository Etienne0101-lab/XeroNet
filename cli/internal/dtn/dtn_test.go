package dtn

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// recordingTransport records sends and can fail at a named bundle.
type recordingTransport struct {
	sent   []Bundle
	failOn string
}

func (r *recordingTransport) Send(_ context.Context, b Bundle, payload []byte) error {
	if b.ID == r.failOn {
		return context.DeadlineExceeded
	}
	r.sent = append(r.sent, b)
	return nil
}

func TestEnqueueAndList(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.Enqueue("ngpfi://node-42/inbox", PriorityInteractive, []byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if b.ID != "b-000001" {
		t.Errorf("first bundle id = %q, want b-000001", b.ID)
	}
	if b.Bytes != 5 || b.Priority != PriorityInteractive {
		t.Errorf("bundle = %+v, want 5 bytes interactive", b)
	}
	// Payload is on disk, opaque.
	p, err := st.Payload(b.ID)
	if err != nil || string(p) != "hello" {
		t.Fatalf("payload read = %q, err %v", p, err)
	}
	list, err := st.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %v, err %v", list, err)
	}
	// Snapshot is the Phase 3 contract + priority/seq.
	raw, err := os.ReadFile(filepath.Join(st.StateDir(), "dtn-queue.json"))
	if err != nil {
		t.Fatal(err)
	}
	var snap queueSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Bundles) != 1 || snap.Bundles[0].Priority != PriorityInteractive || snap.Bundles[0].Seq != 1 {
		t.Errorf("snapshot = %+v", snap)
	}
	if _, err := Open(st.StateDir()); err != nil {
		t.Fatalf("reopen after enqueue: %v", err)
	}
}

func TestFlushOrderStrictPriorityFIFO(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Enqueue in mixed order: bulk, background, interactive, bulk.
	if _, err := st.Enqueue("a", PriorityBulk, []byte("1")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Enqueue("a", PriorityBackground, []byte("2")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Enqueue("a", PriorityInteractive, []byte("3")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Enqueue("a", PriorityBulk, []byte("4")); err != nil {
		t.Fatal(err)
	}
	// Flush through the sink transport (the production path): it
	// records each handoff in the delivery log, which is also what
	// the flushed counter is derived from.
	tr := &SinkTransport{StateDir: st.StateDir()}
	flushed, err := st.Flush(context.Background(), tr)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"b-000003", "b-000001", "b-000004", "b-000002"} // interactive, bulk FIFO, background
	if len(flushed) != 4 {
		t.Fatalf("flushed %d, want 4", len(flushed))
	}
	for i, id := range want {
		if flushed[i].ID != id {
			t.Errorf("flush order[%d] = %s, want %s (full: %v)", i, flushed[i].ID, id, flushed)
		}
	}
	list, _ := st.List()
	if len(list) != 0 {
		t.Errorf("queue not empty after flush: %v", list)
	}
	// Delivery audit log has all four in flush order.
	dels, err := st.Deliveries()
	if err != nil || len(dels) != 4 {
		t.Fatalf("deliveries = %v, err %v", dels, err)
	}
	for i, id := range want {
		if dels[i].ID != id {
			t.Errorf("delivery[%d] = %s, want %s", i, dels[i].ID, id)
		}
	}
}

func TestFlushStopsAtFirstError(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := st.Enqueue("a", PriorityBulk, []byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	tr := &recordingTransport{failOn: "b-000002"}
	flushed, err := st.Flush(context.Background(), tr)
	if err == nil {
		t.Fatal("flush with a failing transport must return an error")
	}
	if len(flushed) != 1 || flushed[0].ID != "b-000001" {
		t.Errorf("flushed = %v, want only b-000001", flushed)
	}
	list, _ := st.List()
	if len(list) != 2 {
		t.Errorf("remaining = %d, want 2 (failed bundle + later one stay queued)", len(list))
	}
}

func TestCrashRecoveryTornWAL(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Enqueue("a", PriorityBulk, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Enqueue("a", PriorityBulk, []byte("two")); err != nil {
		t.Fatal(err)
	}
	// Simulate kill -9 mid-write: a torn (partial) WAL line.
	f, err := os.OpenFile(filepath.Join(dir, "dtn", "wal.log"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"op":"enqueue","bundle":{"id":"b-000003","destination":"a","pri`); err != nil {
		t.Fatal(err)
	}
	f.Close()
	// Reopen must recover the two good bundles and truncate the torn tail.
	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen after torn WAL: %v", err)
	}
	list, err := st2.List()
	if err != nil || len(list) != 2 {
		t.Fatalf("recovered list = %v, err %v (want 2)", list, err)
	}
	// The truncated WAL must no longer contain the torn fragment.
	raw, _ := os.ReadFile(filepath.Join(dir, "dtn", "wal.log"))
	if strings.Contains(string(raw), "b-000003") {
		t.Error("torn WAL tail was not truncated")
	}
	// A third enqueue after recovery continues the sequence.
	b, err := st2.Enqueue("a", PriorityBulk, []byte("three"))
	if err != nil {
		t.Fatal(err)
	}
	if b.ID != "b-000003" {
		t.Errorf("post-recovery id = %s, want b-000003", b.ID)
	}
}

func TestOrphanPayloadReaped(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Enqueue("a", PriorityBulk, []byte("keep")); err != nil {
		t.Fatal(err)
	}
	// An orphan: payload written, crash before the WAL record.
	if err := os.WriteFile(filepath.Join(dir, "dtn", "payloads", "b-999999.bin"), []byte("orphan"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "dtn", "payloads", "b-999999.bin")); !os.IsNotExist(err) {
		t.Error("orphan payload was not reaped on open")
	}
	list, _ := st.List()
	if len(list) != 1 {
		t.Errorf("list = %d after reaping, want 1", len(list))
	}
}

func TestSnapshotFallbackNoWAL(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Enqueue("a", PriorityBulk, []byte("one")); err != nil {
		t.Fatal(err)
	}
	// Remove the WAL: the Phase 3 snapshot (extended with priority/seq)
	// must load, and a missing priority reads as bulk.
	if err := os.Remove(filepath.Join(dir, "dtn", "wal.log")); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "dtn-queue.json"))
	var snap queueSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	snap.Bundles[0].Priority = "" // a Phase 3 hook-created snapshot
	data, _ := json.Marshal(snap)
	if err := os.WriteFile(filepath.Join(dir, "dtn-queue.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	list, err := st2.List()
	if err != nil || len(list) != 1 || list[0].Priority != PriorityBulk {
		t.Fatalf("snapshot fallback list = %v, err %v", list, err)
	}
}

func TestCorruptSnapshotNoWALIsError(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = st
	if err := os.Remove(filepath.Join(dir, "dtn", "wal.log")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dtn-queue.json"), []byte(`{broken`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil {
		t.Error("corrupt snapshot with no WAL must fail Open")
	}
}

func TestStatsAndMetrics(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Enqueue("a", PriorityInteractive, []byte("1")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Enqueue("a", PriorityBulk, []byte("2")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Enqueue("a", PriorityBulk, []byte("3")); err != nil {
		t.Fatal(err)
	}
	stats, err := st.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.Total != 3 || stats.Depth[PriorityInteractive] != 1 || stats.Depth[PriorityBulk] != 2 || stats.Depth[PriorityBackground] != 0 {
		t.Errorf("stats = %+v", stats)
	}
	if stats.OldestID != "b-000001" || stats.OldestAgeS < 0 || stats.OldestAgeS > 60 {
		t.Errorf("oldest = %s age %.1f", stats.OldestID, stats.OldestAgeS)
	}
	mt, err := st.MetricsText()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`dtn_queue_depth{class="interactive"} 1`,
		`dtn_queue_depth{class="bulk"} 2`,
		`dtn_queue_depth{class="background"} 0`,
		"dtn_oldest_bundle_age_seconds",
		"dtn_bundles_enqueued_total 3",
		"dtn_bundles_flushed_total 0",
	} {
		if !strings.Contains(mt, want) {
			t.Errorf("metrics missing %q:\n%s", want, mt)
		}
	}
	// After a flush (through the sink transport, the production
	// path) the counters move.
	if _, err := st.Flush(context.Background(), &SinkTransport{StateDir: st.StateDir()}); err != nil {
		t.Fatal(err)
	}
	mt, _ = st.MetricsText()
	if !strings.Contains(mt, "dtn_bundles_flushed_total 3") {
		t.Errorf("metrics after flush:\n%s", mt)
	}
}

func TestServiceTick(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Enqueue("a", PriorityBulk, []byte("x")); err != nil {
		t.Fatal(err)
	}
	tr := &recordingTransport{}
	svc := NewService(st, tr, 60*time.Second)
	// P4: never flushes on a tick.
	if _, err := svc.Tick(context.Background(), "P4"); err != nil {
		t.Fatal(err)
	}
	if len(tr.sent) != 0 {
		t.Error("service flushed while on P4")
	}
	// Marker file: flushes now, on any non-P4 tier.
	if err := os.WriteFile(filepath.Join(st.StateDir(), "dtn-flush-requested"), []byte{}, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Tick(context.Background(), "P1"); err != nil {
		t.Fatal(err)
	}
	if len(tr.sent) != 1 {
		t.Errorf("marker tick flushed %d, want 1", len(tr.sent))
	}
	if _, err := os.Stat(filepath.Join(st.StateDir(), "dtn-flush-requested")); !os.IsNotExist(err) {
		t.Error("marker file was not consumed")
	}
}

func TestSinkTransportWritesDeliveryLog(t *testing.T) {
	dir := t.TempDir()
	sink := &SinkTransport{StateDir: dir}
	b := Bundle{ID: "b-000001", Destination: "a", Priority: PriorityBulk, Bytes: 3, Seq: 1}
	if err := sink.Send(context.Background(), b, []byte("abc")); err != nil {
		t.Fatal(err)
	}
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	dels, err := st.Deliveries()
	if err != nil || len(dels) != 1 || dels[0].ID != "b-000001" || dels[0].Transport != "uplink" {
		t.Fatalf("deliveries = %v, err %v", dels, err)
	}
}

func TestEnqueueValidation(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Enqueue("", PriorityBulk, []byte("x")); err == nil {
		t.Error("empty destination must fail")
	}
	if _, err := st.Enqueue("a", "urgent", []byte("x")); err == nil {
		t.Error("unknown priority must fail")
	}
}
