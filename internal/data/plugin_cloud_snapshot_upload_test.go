package data

import (
	"context"
	"testing"
	"time"
)

// ut-docs#8637 (ADR-0270 section 4): the upload side of the plugin cloud
// snapshot queue. Real migrated database.

func snapNow() time.Time { return time.Now().UTC().Truncate(time.Second) }

func TestCloudSnapshotSendable_QueuedUntilSent(t *testing.T) {
	d := openMigratedDB(t, "cloud-snapshot-upload.db")
	repo := NewCloudSnapshotRepo(d.DB)
	ctx := context.Background()
	now := snapNow()
	if has, err := repo.HasSendable(ctx, now); err != nil || has {
		t.Fatalf("empty queue: has=%v err=%v", has, err)
	}
	if _, _, err := repo.Put(ctx, "p.one", "feed", []byte(`{"a":1}`), now); err != nil {
		t.Fatal(err)
	}
	rows, err := repo.Sendable(ctx, now, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
	got := rows[0]
	if got.PluginID != "p.one" || got.Name != "feed" || got.Rev != 1 || string(got.Payload) != `{"a":1}` {
		t.Fatalf("row %+v", got)
	}
	if err := repo.MarkSent(ctx, "p.one", "feed", 1, now); err != nil {
		t.Fatal(err)
	}
	if has, _ := repo.HasSendable(ctx, now); has {
		t.Fatal("a sent rev must not be sendable")
	}
	st, _ := repo.Status(ctx, "p.one")
	if len(st) != 1 || st[0].Queued != 0 || st[0].LastSent == "" {
		t.Fatalf("status %+v", st)
	}
	// A new put makes a new rev: owed again.
	if _, _, err := repo.Put(ctx, "p.one", "feed", []byte(`{"a":2}`), now); err != nil {
		t.Fatal(err)
	}
	if rows, _ := repo.Sendable(ctx, now, 10); len(rows) != 1 || rows[0].Rev != 2 {
		t.Fatalf("after new put: %+v", rows)
	}
}

// A put that lands while rev 1 is in flight is not lost when rev 1 is acked.
func TestCloudSnapshotMarkSent_OlderRevKeepsNewerOwed(t *testing.T) {
	d := openMigratedDB(t, "cloud-snapshot-upload-race.db")
	repo := NewCloudSnapshotRepo(d.DB)
	ctx := context.Background()
	now := snapNow()
	repo.Put(ctx, "p.one", "feed", []byte(`1`), now)
	repo.Put(ctx, "p.one", "feed", []byte(`2`), now)
	if err := repo.MarkSent(ctx, "p.one", "feed", 1, now); err != nil {
		t.Fatal(err)
	}
	if rows, _ := repo.Sendable(ctx, now, 10); len(rows) != 1 || rows[0].Rev != 2 {
		t.Fatalf("rev 2 must stay owed: %+v", rows)
	}
	// A refusal of the older rev says nothing about the newer one.
	if err := repo.MarkRefused(ctx, "p.one", "feed", 1, "invalid_request", now, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if rows, _ := repo.Sendable(ctx, now, 10); len(rows) != 1 {
		t.Fatalf("a stale refusal hid rev 2: %+v", rows)
	}
}

func TestCloudSnapshotMarkRefused(t *testing.T) {
	d := openMigratedDB(t, "cloud-snapshot-upload-refused.db")
	repo := NewCloudSnapshotRepo(d.DB)
	ctx := context.Background()
	now := snapNow()

	// Refused for good: never resent, until a new put.
	repo.Put(ctx, "p.one", "final", []byte(`1`), now)
	if err := repo.MarkRefused(ctx, "p.one", "final", 1, "invalid_request", now, time.Time{}); err != nil {
		t.Fatal(err)
	}
	// Refused, may pass: resent once the retry time has come.
	repo.Put(ctx, "p.one", "later", []byte(`1`), now)
	if err := repo.MarkRefused(ctx, "p.one", "later", 1, "plan_not_entitled", now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if rows, _ := repo.Sendable(ctx, now.Add(59*time.Minute), 10); len(rows) != 0 {
		t.Fatalf("refused revs resent early: %+v", rows)
	}
	rows, _ := repo.Sendable(ctx, now.Add(time.Hour), 10)
	if len(rows) != 1 || rows[0].Name != "later" {
		t.Fatalf("after the retry time: %+v", rows)
	}
	st, _ := repo.Status(ctx, "p.one")
	if len(st) != 2 || st[0].LastRefusal != "invalid_request" || st[1].LastRefusal != "plan_not_entitled" {
		t.Fatalf("status %+v", st)
	}
	// A new put clears the refusal and its retry time.
	repo.Put(ctx, "p.one", "final", []byte(`2`), now)
	repo.Put(ctx, "p.one", "later", []byte(`2`), now)
	if rows, _ := repo.Sendable(ctx, now, 10); len(rows) != 2 {
		t.Fatalf("new revs must be owed at once: %+v", rows)
	}
	// Sent clears the refusal.
	repo.MarkRefused(ctx, "p.one", "final", 2, "feature_off", now, now.Add(time.Hour))
	repo.MarkSent(ctx, "p.one", "final", 2, now.Add(2*time.Hour))
	st, _ = repo.Status(ctx, "p.one")
	if st[0].LastRefusal != "" {
		t.Fatalf("sent must clear the refusal: %+v", st[0])
	}
}

func TestCloudSnapshotSendable_Limit(t *testing.T) {
	d := openMigratedDB(t, "cloud-snapshot-upload-limit.db")
	repo := NewCloudSnapshotRepo(d.DB)
	ctx := context.Background()
	now := snapNow()
	for _, n := range []string{"a", "b", "c"} {
		repo.Put(ctx, "p.one", n, []byte(`1`), now)
	}
	if rows, _ := repo.Sendable(ctx, now, 2); len(rows) != 2 {
		t.Fatalf("limit: %d rows", len(rows))
	}
}

// Overdue feeds the status chip: refused revs, and revs unsent for longer
// than the grace.
func TestCloudSnapshotOverdue(t *testing.T) {
	d := openMigratedDB(t, "cloud-snapshot-upload-overdue.db")
	repo := NewCloudSnapshotRepo(d.DB)
	ctx := context.Background()
	now := snapNow()
	grace := 10 * time.Minute
	repo.Put(ctx, "p.one", "a", []byte(`1`), now)
	if n, err := repo.Overdue(ctx, now.Add(time.Minute), grace); err != nil || n != 0 {
		t.Fatalf("fresh row overdue: n=%d err=%v", n, err)
	}
	if n, _ := repo.Overdue(ctx, now.Add(11*time.Minute), grace); n != 1 {
		t.Fatalf("old unsent row: n=%d", n)
	}
	repo.MarkRefused(ctx, "p.one", "a", 1, "invalid_request", now, time.Time{})
	if n, _ := repo.Overdue(ctx, now.Add(time.Minute), grace); n != 1 {
		t.Fatalf("refused row: n=%d", n)
	}
	repo.Put(ctx, "p.one", "a", []byte(`2`), now)
	repo.MarkSent(ctx, "p.one", "a", 2, now)
	if n, _ := repo.Overdue(ctx, now.Add(time.Hour), grace); n != 0 {
		t.Fatalf("sent row overdue: n=%d", n)
	}
}

// A rev core held back because the shop's gate is closed is not a failure.
func TestCloudSnapshotOverdue_GateClosedIsNotAFailure(t *testing.T) {
	d := openMigratedDB(t, "cloud-snapshot-upload-gate.db")
	repo := NewCloudSnapshotRepo(d.DB)
	ctx := context.Background()
	now := snapNow()
	repo.Put(ctx, "p.one", "a", []byte(`1`), now)
	repo.MarkRefused(ctx, "p.one", "a", 1, CloudSnapshotGateClosed, now, now.Add(time.Hour))
	if n, _ := repo.Overdue(ctx, now.Add(24*time.Hour), time.Minute); n != 0 {
		t.Fatalf("gate-closed row counted as overdue: n=%d", n)
	}
}

// The gate reopened and the plugin put the same bytes again (the put itself
// passed the gate): the held rev is owed at once, not an hour later.
func TestCloudSnapshotPut_SameBytesReleaseAGateHeldRev(t *testing.T) {
	d := openMigratedDB(t, "cloud-snapshot-upload-release.db")
	repo := NewCloudSnapshotRepo(d.DB)
	ctx := context.Background()
	now := snapNow()
	repo.Put(ctx, "p.one", "a", []byte(`1`), now)
	repo.MarkRefused(ctx, "p.one", "a", 1, CloudSnapshotGateClosed, now, now.Add(time.Hour))
	rev, changed, err := repo.Put(ctx, "p.one", "a", []byte(`1`), now)
	if err != nil || changed || rev != 1 {
		t.Fatalf("rev=%d changed=%v err=%v: identical bytes must not move the rev", rev, changed, err)
	}
	if rows, _ := repo.Sendable(ctx, now, 10); len(rows) != 1 {
		t.Fatalf("the held rev was not released: %+v", rows)
	}
	// A refusal by the cloud is not released by the same bytes.
	repo.MarkRefused(ctx, "p.one", "a", 1, "plan_not_entitled", now, now.Add(time.Hour))
	repo.Put(ctx, "p.one", "a", []byte(`1`), now)
	if rows, _ := repo.Sendable(ctx, now, 10); len(rows) != 0 {
		t.Fatalf("the cloud's refusal was dropped by an identical put: %+v", rows)
	}
}
