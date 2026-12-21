package data

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/db"
)

// ut-docs#7598: ApplyMainJournalEpoch re-queues what a replica pushed after
// the main till's backup, and stores the seen epoch, in one transaction.

func epochSetSetting(t *testing.T, dbx *posTestDB, k, v string) {
	t.Helper()
	setRestoreSetting(t, dbx, k, v)
}

func epochGetSetting(t *testing.T, dbx *posTestDB, k string) string {
	t.Helper()
	var v string
	err := dbx.d.DB.QueryRow(`SELECT value FROM settings WHERE key = ?`, k).Scan(&v)
	if err != nil && v == "" {
		return ""
	}
	return v
}

func epochMark(t *testing.T, dbx *posTestDB, id string, at time.Time) {
	t.Helper()
	if _, err := dbx.d.DB.Exec(`INSERT INTO sales_pushed (sale_id, pushed_at) VALUES (?, ?)`, id, at.UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
}

func epochMarkerCount(t *testing.T, dbx *posTestDB) int {
	t.Helper()
	var n int
	if err := dbx.d.DB.QueryRow(`SELECT COUNT(*) FROM sales_pushed`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func epochAsReplica(t *testing.T, dbx *posTestDB) {
	t.Helper()
	epochSetSetting(t, dbx, "sync.primary_url", "https://main.invalid")
}

func TestApplyMainJournalEpoch_RequeuesSinceAndStoresSeen_7598(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	epochAsReplica(t, dbx)
	now := time.Now().UTC()
	epochMark(t, dbx, "old", now.Add(-72*time.Hour))
	epochMark(t, dbx, "mid", now.Add(-time.Hour))
	epochMark(t, dbx, "new", now)
	since := now.Add(-2 * time.Hour)
	got, err := dbx.repo.ApplyMainJournalEpoch(context.Background(), "", "E1", &since)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Applied || got.Requeued != 2 {
		t.Fatalf("got %+v, want applied with 2 requeued", got)
	}
	if n := epochMarkerCount(t, dbx); n != 1 {
		t.Fatalf("%d markers left, want 1 (the old one)", n)
	}
	if v := epochGetSetting(t, dbx, SeenJournalEpochKey); v != "E1" {
		t.Fatalf("seen epoch %q, want E1", v)
	}
}

func TestNoSaleAndClearedBasketCursorsRewound_7598(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	epochAsReplica(t, dbx)
	now := time.Now().UTC()
	since := now.Add(-2 * time.Hour)
	sinceStr := since.Format(time.RFC3339)
	epochSetSetting(t, dbx, "sync.no_sale_push_cursor", now.Format(time.RFC3339)+"|abc")
	epochSetSetting(t, dbx, "sync.cleared_basket_push_cursor", now.Add(-5*time.Hour).Format(time.RFC3339)+"|abc")
	if _, err := dbx.repo.ApplyMainJournalEpoch(context.Background(), "", "E1", &since); err != nil {
		t.Fatal(err)
	}
	if v := epochGetSetting(t, dbx, "sync.no_sale_push_cursor"); v != sinceStr+"|" {
		t.Fatalf("no-sale cursor %q, want rewound to %q", v, sinceStr+"|")
	}
	if v := epochGetSetting(t, dbx, "sync.cleared_basket_push_cursor"); v != now.Add(-5*time.Hour).Format(time.RFC3339)+"|abc" {
		t.Fatalf("an earlier cursor moved forward: %q", v)
	}
}

// Owner 2026-12-20: a restored main till lost the comp/waste removals it had
// taken since the restore point; the replica's push cursor rewinds to resend.
func TestShrinkageStockCursorRewound_7598(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	epochAsReplica(t, dbx)
	now := time.Now().UTC()
	since := now.Add(-2 * time.Hour)
	epochSetSetting(t, dbx, "sync.shrinkage_stock_push_cursor", now.Format(time.RFC3339)+"|remove:x")
	if _, err := dbx.repo.ApplyMainJournalEpoch(context.Background(), "", "E1", &since); err != nil {
		t.Fatal(err)
	}
	if v := epochGetSetting(t, dbx, "sync.shrinkage_stock_push_cursor"); v != since.Format(time.RFC3339)+"|" {
		t.Fatalf("shrinkage stock cursor %q, want rewound", v)
	}
}

func TestRewindPushCursor_7598(t *testing.T) {
	since := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC) // fixed-date:ok pure function, no clock read
	for _, c := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"", "", false},
		{"garbage", "", false},
		{"|abc", "", false},
		{"2030-01-02T03:04:05Z|x", "", false}, // equal: not after
		{"2030-01-03T00:00:00Z|x", "2030-01-02T03:04:05Z|", true},
		{"2029-12-31T00:00:00Z|x", "", false},
	} {
		got, ok := rewindPushCursor(c.in, since)
		if got != c.want || ok != c.ok {
			t.Errorf("rewindPushCursor(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestApplyMainJournalEpoch_SeenMismatchWritesNothing_7598(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	epochAsReplica(t, dbx)
	epochSetSetting(t, dbx, SeenJournalEpochKey, "other")
	epochMark(t, dbx, "m", time.Now())
	since := time.Now().Add(-time.Hour)
	got, err := dbx.repo.ApplyMainJournalEpoch(context.Background(), "stale", "E2", &since)
	if err != nil {
		t.Fatal(err)
	}
	if got.Applied || got.Requeued != 0 {
		t.Fatalf("got %+v, want nothing applied", got)
	}
	if epochMarkerCount(t, dbx) != 1 || epochGetSetting(t, dbx, SeenJournalEpochKey) != "other" {
		t.Fatal("a mismatch wrote something")
	}
}

func TestApplyMainJournalEpoch_NotReplicaWritesNothing_7598(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	epochMark(t, dbx, "m", time.Now())
	since := time.Now().Add(-time.Hour)
	_, err := dbx.repo.ApplyMainJournalEpoch(context.Background(), "", "E1", &since)
	if !errors.Is(err, ErrNotReplica) {
		t.Fatalf("err %v, want ErrNotReplica", err)
	}
	if epochMarkerCount(t, dbx) != 1 || epochGetSetting(t, dbx, SeenJournalEpochKey) != "" {
		t.Fatal("a non-replica wrote something")
	}
}

func TestRequeueAndSeenEpochCommitTogether_7598(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	epochAsReplica(t, dbx)
	now := time.Now().UTC()
	epochMark(t, dbx, "m", now)
	cur := now.Format(time.RFC3339) + "|abc"
	epochSetSetting(t, dbx, "sync.no_sale_push_cursor", cur)
	for _, ev := range []string{"INSERT", "UPDATE"} {
		if _, err := dbx.d.DB.Exec(`CREATE TRIGGER boom_` + ev + ` BEFORE ` + ev + ` ON settings WHEN NEW.key = 'sync.seen_journal_epoch' BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
			t.Fatal(err)
		}
	}
	since := now.Add(-time.Hour)
	if _, err := dbx.repo.ApplyMainJournalEpoch(context.Background(), "", "E1", &since); err == nil {
		t.Fatal("want the injected failure")
	}
	if epochMarkerCount(t, dbx) != 1 {
		t.Fatal("the markers were deleted although the seen epoch failed")
	}
	if v := epochGetSetting(t, dbx, "sync.no_sale_push_cursor"); v != cur {
		t.Fatalf("cursor changed to %q", v)
	}
}

// A join snapshot's markers (db.JoinSnapshotPushedAt) are the main till's own
// sales: no re-queue point reaches them, not even the no-activity cut minus
// the skew, while this till's own pushes go again.
func TestApplyMainJournalEpoch_KeepsJoinSnapshotMarkers_7598(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	epochAsReplica(t, dbx)
	if _, err := dbx.d.DB.Exec(`INSERT INTO sales_pushed (sale_id, pushed_at) VALUES ('snap', ?)`, db.JoinSnapshotPushedAt); err != nil {
		t.Fatal(err)
	}
	epochMark(t, dbx, "own", time.Now().Add(-90*24*time.Hour))
	noActivity, err := time.Parse(time.RFC3339, JournalEpochCutNoActivity)
	if err != nil {
		t.Fatal(err)
	}
	since := noActivity.Add(-JournalEpochRequeueSkew)
	got, err := dbx.repo.ApplyMainJournalEpoch(context.Background(), "", "E1", &since)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Applied || got.Requeued != 1 {
		t.Fatalf("got %+v, want applied with 1 requeued (the own sale)", got)
	}
	var left string
	if err := dbx.d.DB.QueryRow(`SELECT sale_id FROM sales_pushed`).Scan(&left); err != nil || left != "snap" {
		t.Fatalf("marker left = %q (%v), want the join snapshot's", left, err)
	}
}
