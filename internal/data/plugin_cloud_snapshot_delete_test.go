package data

import (
	"context"
	"testing"
)

// ADR-0270 section 5 (ut-docs#8637): a snapshot the cloud holds is deleted
// there once its upload is switched off or its plugin is uninstalled. The
// queue keeps one pending delete per (plugin, name) until the cloud has it.

func pendingDeletes(t *testing.T, r *CloudSnapshotRepo) []CloudSnapshotRef {
	t.Helper()
	got, err := r.PendingDeletes(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// Contract B2 rule 1: the queued row is dropped (nothing more may be
// uploaded) and a pending delete recorded, in one step. Rule 2: a put once
// the switch is back on drops the pending delete; no row is owed while one
// is pending.
func TestCloudSnapshotWithdraw_DropsTheRowAndQueuesOneDelete(t *testing.T) {
	r := NewCloudSnapshotRepo(openMigratedDB(t, "snap-withdraw.db").DB)
	ctx, now := context.Background(), snapNow()
	if _, _, err := r.Put(ctx, "p", "a", []byte(`{"v":1}`), now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Put(ctx, "p", "never", []byte(`{"v":1}`), now); err != nil {
		t.Fatal(err)
	}
	if err := r.MarkSent(ctx, "p", "a", 1, now); err != nil {
		t.Fatal(err)
	}
	sent, err := r.SentSnapshots(ctx)
	if err != nil || len(sent) != 1 || sent[0] != (CloudSnapshotRef{PluginID: "p", Name: "a"}) {
		t.Fatalf("sent %v err %v, want only the sent snapshot", sent, err)
	}
	if err := r.Withdraw(ctx, "p", "a", now); err != nil {
		t.Fatal(err)
	}
	if got := pendingDeletes(t, r); len(got) != 1 || got[0] != (CloudSnapshotRef{PluginID: "p", Name: "a"}) {
		t.Fatalf("pending deletes %v", got)
	}
	st, _ := r.Status(ctx, "p")
	if len(st) != 1 || st[0].Name != "never" {
		t.Fatalf("rows %v: the withdrawn row must be dropped, the never-sent one kept", st)
	}
	if sent, _ := r.SentSnapshots(ctx); len(sent) != 0 {
		t.Fatalf("still sent after withdraw: %v", sent)
	}
	// A second withdraw (nothing left to drop) queues nothing more.
	if err := r.Withdraw(ctx, "p", "a", now); err != nil {
		t.Fatal(err)
	}
	if got := pendingDeletes(t, r); len(got) != 1 {
		t.Fatalf("pending deletes %v", got)
	}
	if err := r.DoneDelete(ctx, "p", "a"); err != nil {
		t.Fatal(err)
	}
	if got := pendingDeletes(t, r); len(got) != 0 {
		t.Fatalf("pending after done: %v", got)
	}

	// Switched off again with a delete pending, then back on before the
	// cloud answered: the put drops the pending delete and is owed as usual.
	if _, _, err := r.Put(ctx, "p", "a", []byte(`{"v":2}`), now); err != nil {
		t.Fatal(err)
	}
	if err := r.MarkSent(ctx, "p", "a", 1, now); err != nil {
		t.Fatal(err)
	}
	if err := r.Withdraw(ctx, "p", "a", now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Put(ctx, "p", "a", []byte(`{"v":3}`), now); err != nil {
		t.Fatal(err)
	}
	if got := pendingDeletes(t, r); len(got) != 0 {
		t.Fatalf("pending deletes %v: a put after the switch is back on drops it", got)
	}
	rows, _ := r.Sendable(ctx, now, 10)
	if len(rows) != 2 {
		t.Fatalf("sendable %v: the new put is owed", rows)
	}
}

func TestCloudSnapshotDeleteForPlugin_QueuesDeletesForSentOnly(t *testing.T) {
	r := NewCloudSnapshotRepo(openMigratedDB(t, "snap-uninstall.db").DB)
	ctx, now := context.Background(), snapNow()
	for _, n := range []string{"a", "b"} {
		if _, _, err := r.Put(ctx, "p", n, []byte(`{}`), now); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := r.Put(ctx, "other", "a", []byte(`{}`), now); err != nil {
		t.Fatal(err)
	}
	if err := r.MarkSent(ctx, "p", "a", 1, now); err != nil {
		t.Fatal(err)
	}
	if err := r.DeleteForPlugin(ctx, "p", now); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.Status(ctx, "p"); len(st) != 0 {
		t.Fatalf("rows left after uninstall: %v", st)
	}
	if st, _ := r.Status(ctx, "other"); len(st) != 1 {
		t.Fatal("another plugin's row was purged")
	}
	if got := pendingDeletes(t, r); len(got) != 1 || got[0] != (CloudSnapshotRef{PluginID: "p", Name: "a"}) {
		t.Fatalf("pending deletes %v, want only the one the cloud holds", got)
	}
}
