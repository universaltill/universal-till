package data

import (
	"context"
	"testing"
	"time"
)

// ADR-0270 section 5, contract B2 (ut-docs#8637): a declared snapshot whose
// upload was seen switched on is deleted in the cloud once it is switched
// off, once per switch-off; a pending delete is cleared only by the cloud's
// answer or by an accepted upload of the same snapshot (review G1, G2).

func pending(t *testing.T, r *CloudSnapshotRepo, now time.Time) []CloudSnapshotPendingDelete {
	t.Helper()
	got, err := r.PendingDeletes(context.Background(), now, 10)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func observe(t *testing.T, r *CloudSnapshotRepo, p, n string, on bool, now time.Time) {
	t.Helper()
	sw := SnapshotSwitchOff
	if on {
		sw = SnapshotSwitchOn
	}
	if _, err := r.ObserveSwitch(context.Background(), p, n, sw, now); err != nil {
		t.Fatal(err)
	}
}

func TestCloudSnapshotSwitch_OffQueuesOneDeleteOnlyAfterOn(t *testing.T) {
	r := NewCloudSnapshotRepo(openMigratedDB(t, "snap-switch.db").DB)
	ctx, now := context.Background(), snapNow()
	// Never seen on: a switch-off owes nothing.
	observe(t, r, "p", "never", false, now)
	if got := pending(t, r, now); len(got) != 0 {
		t.Fatalf("pending %v for a snapshot never switched on", got)
	}
	// Seen on (no upload needed: an earlier main till may have sent it).
	observe(t, r, "p", "a", true, now)
	if _, _, err := r.Put(ctx, "p", "a", []byte(`{"v":1}`), now); err != nil {
		t.Fatal(err)
	}
	queued, err := r.ObserveSwitch(ctx, "p", "a", SnapshotSwitchOff, now)
	if err != nil || !queued {
		t.Fatalf("queued %v err %v, want a new delete", queued, err)
	}
	got := pending(t, r, now)
	if len(got) != 1 || got[0].PluginID != "p" || got[0].Name != "a" || got[0].Queued {
		t.Fatalf("pending %+v, want one delete and the queued row dropped", got)
	}
	if st, _ := r.Status(ctx, "p"); len(st) != 0 {
		t.Fatalf("rows %v: nothing more may be uploaded once off", st)
	}
	// Still off on later ticks: nothing more.
	if queued, _ := r.ObserveSwitch(ctx, "p", "a", SnapshotSwitchOff, now); queued {
		t.Fatal("a second delete for the same switch-off")
	}
}

// G1: off, on, off again before the new row was uploaded: the delete is
// still owed and the new row is dropped.
func TestCloudSnapshotSwitch_OffOnOffBeforeUploadKeepsTheDelete(t *testing.T) {
	r := NewCloudSnapshotRepo(openMigratedDB(t, "snap-switch-g1.db").DB)
	ctx, now := context.Background(), snapNow()
	observe(t, r, "p", "a", true, now)
	observe(t, r, "p", "a", false, now)
	observe(t, r, "p", "a", true, now)
	if _, _, err := r.Put(ctx, "p", "a", []byte(`{"v":2}`), now); err != nil {
		t.Fatal(err)
	}
	if got := pending(t, r, now); len(got) != 1 || !got[0].Queued {
		t.Fatalf("pending %+v: a queued put must not clear the delete", got)
	}
	observe(t, r, "p", "a", false, now)
	if got := pending(t, r, now); len(got) != 1 || got[0].Queued {
		t.Fatalf("pending %+v, want the delete kept and the queued row dropped", got)
	}
}

// G1: off, on, and the new upload accepted: the upload replaced the cloud's
// copy, so the delete is dropped and the snapshot is armed again.
func TestCloudSnapshotSwitch_AcceptedUploadClearsTheDelete(t *testing.T) {
	r := NewCloudSnapshotRepo(openMigratedDB(t, "snap-switch-accepted.db").DB)
	ctx, now := context.Background(), snapNow()
	observe(t, r, "p", "a", true, now)
	observe(t, r, "p", "a", false, now)
	if _, _, err := r.Put(ctx, "p", "a", []byte(`{"v":2}`), now); err != nil {
		t.Fatal(err)
	}
	if err := r.MarkSent(ctx, "p", "a", 1, now); err != nil {
		t.Fatal(err)
	}
	if got := pending(t, r, now); len(got) != 0 {
		t.Fatalf("pending %v after an accepted upload", got)
	}
	if queued, _ := r.ObserveSwitch(ctx, "p", "a", SnapshotSwitchOff, now); !queued {
		t.Fatal("the accepted upload must re-arm the delete")
	}
}

func TestCloudSnapshotSwitch_FailedDeleteWaitsForItsOwnRetry(t *testing.T) {
	r := NewCloudSnapshotRepo(openMigratedDB(t, "snap-switch-retry.db").DB)
	ctx, now := context.Background(), snapNow()
	observe(t, r, "p", "a", true, now)
	observe(t, r, "p", "a", false, now)
	if err := r.DeleteFailed(ctx, "p", "a", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := pending(t, r, now); len(got) != 0 {
		t.Fatalf("pending %v before its retry time", got)
	}
	got := pending(t, r, now.Add(time.Minute))
	if len(got) != 1 || got[0].Tries != 1 {
		t.Fatalf("pending %+v, want it back with one try counted", got)
	}
	if err := r.DoneDelete(ctx, "p", "a"); err != nil {
		t.Fatal(err)
	}
	if got := pending(t, r, now.Add(time.Hour)); len(got) != 0 {
		t.Fatalf("pending after done: %v", got)
	}
	// Answered while still off: no second delete until it is seen on again,
	// not even as a "first sight" with the grant held.
	for _, sw := range []CloudSnapshotSwitch{SnapshotSwitchOff, SnapshotSwitchOffGrantHeld} {
		if queued, _ := r.ObserveSwitch(ctx, "p", "a", sw, now); queued {
			t.Fatalf("deleted again without being switched on (%v)", sw)
		}
	}
	observe(t, r, "p", "a", true, now)
	if queued, _ := r.ObserveSwitch(ctx, "p", "a", SnapshotSwitchOff, now); !queued {
		t.Fatal("seen on again: a switch-off must delete again")
	}
}

// First sight (a restored, re-enrolled or replacement main till): off with
// the cloud:records grant held (only the plugin's own setting off) owes one
// delete, once; off without the grant owes none.
func TestCloudSnapshotSwitch_FirstSightOffWithGrantHeldOwesOneDelete(t *testing.T) {
	r := NewCloudSnapshotRepo(openMigratedDB(t, "snap-switch-first.db").DB)
	ctx, now := context.Background(), snapNow()
	queued, err := r.ObserveSwitch(ctx, "p", "held", SnapshotSwitchOffGrantHeld, now)
	if err != nil || !queued {
		t.Fatalf("queued %v err %v, want one delete at first sight", queued, err)
	}
	if queued, _ := r.ObserveSwitch(ctx, "p", "nogrant", SnapshotSwitchOff, now); queued {
		t.Fatal("a delete without the grant")
	}
	if got := pending(t, r, now); len(got) != 1 || got[0].Name != "held" {
		t.Fatalf("pending %+v", got)
	}
	if err := r.DoneDelete(ctx, "p", "held"); err != nil {
		t.Fatal(err)
	}
	if queued, _ := r.ObserveSwitch(ctx, "p", "held", SnapshotSwitchOffGrantHeld, now); queued {
		t.Fatal("a second first-sight delete")
	}
	if got := pending(t, r, now); len(got) != 0 {
		t.Fatalf("pending %+v", got)
	}
}

// Uninstall: every snapshot seen on, queued, or on right now (the names the
// plugin's manifest declares, read before removal) gets a delete; the rows
// are purged; another plugin is untouched.
func TestCloudSnapshotDeleteForPlugin_QueuesDeletes(t *testing.T) {
	r := NewCloudSnapshotRepo(openMigratedDB(t, "snap-uninstall.db").DB)
	ctx, now := context.Background(), snapNow()
	observe(t, r, "p", "armed", true, now)
	if _, _, err := r.Put(ctx, "p", "queued", []byte(`{}`), now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Put(ctx, "other", "a", []byte(`{}`), now); err != nil {
		t.Fatal(err)
	}
	observe(t, r, "other", "a", true, now)
	if err := r.DeleteForPlugin(ctx, "p", []string{"on-now"}, now); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.Status(ctx, "p"); len(st) != 0 {
		t.Fatalf("rows left after uninstall: %v", st)
	}
	if st, _ := r.Status(ctx, "other"); len(st) != 1 {
		t.Fatal("another plugin's row was purged")
	}
	got := pending(t, r, now)
	names := map[string]bool{}
	for _, g := range got {
		if g.PluginID != "p" {
			t.Fatalf("pending %+v: another plugin got a delete", g)
		}
		names[g.Name] = true
	}
	if len(got) != 3 || !names["armed"] || !names["queued"] || !names["on-now"] {
		t.Fatalf("pending %+v", got)
	}
}

// Review I5 (a), contract B2 rule 1: a switch-off drops the queued row even
// for a snapshot never seen on (grant revoked before the first look); no
// delete is owed for it.
func TestCloudSnapshotSwitch_OffDropsTheQueuedRowWithoutADelete(t *testing.T) {
	r := NewCloudSnapshotRepo(openMigratedDB(t, "snap-switch-drop.db").DB)
	ctx, now := context.Background(), snapNow()
	if _, _, err := r.Put(ctx, "p", "a", []byte(`{"v":1}`), now); err != nil {
		t.Fatal(err)
	}
	observe(t, r, "p", "a", false, now)
	if st, _ := r.Status(ctx, "p"); len(st) != 0 {
		t.Fatalf("rows %v: a switch-off must drop the queued row", st)
	}
	if got := pending(t, r, now); len(got) != 0 {
		t.Fatalf("pending %+v for a snapshot never seen on", got)
	}
}
