package data

import (
	"context"
	"testing"
	"time"
)

// Tester edge cases for ut-docs#8210.

func TestNextOfflineDisplayNo_StoredGarbageFallsBackToLegacy(t *testing.T) {
	for _, v := range []string{"abc", "1", "0", "-3", "10000", "", "5x"} {
		t.Run("v_"+v, func(t *testing.T) {
			dbx := newPOSLifecycleTestDB(t)
			setRestoreSetting(t, dbx, "sync.receipt_prefix", "M1a2b3c4d-")
			setRestoreSetting(t, dbx, OrderNoTillNoKey, v)
			got := offlineNo(t, dbx)
			twin := newPOSLifecycleTestDB(t)
			setRestoreSetting(t, twin, "sync.receipt_prefix", "M1a2b3c4d-")
			want, err := twin.repo.NextDisplayNo(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("stored %q: got %q, want legacy %q", v, got, want)
			}
		})
	}
	dbx := newPOSLifecycleTestDB(t)
	setRestoreSetting(t, dbx, "sync.receipt_prefix", "")
	setRestoreSetting(t, dbx, OrderNoTillNoKey, " 7 ")
	if got := offlineNo(t, dbx); got != "G1" {
		t.Fatalf("padded 7: got %q, want G1", got)
	}
}

func TestGrantOrderNoTillNo_MaxTillNoReached(t *testing.T) {
	r, exec := grantDB(t, "grant-max.db")
	exec(`INSERT INTO settings (key, value) VALUES (?, '9999')`, TillNoHighWaterSettingsKey)
	exec(`INSERT INTO tills (id, name, bearer_hash, role, receipt_prefix) VALUES ('m','M','x','additional','M1a2b3c4d-')`)
	n, err := r.GrantOrderNoTillNo(context.Background(), "m")
	if err == nil || n != 0 {
		t.Fatalf("got %d, %v; want an error at the cap", n, err)
	}
	var c int
	_ = r.db.QueryRow(`SELECT COUNT(*) FROM number_series WHERE kind = 'order_till_no'`).Scan(&c)
	if c != 0 || hwOf(t, r) != "9999" {
		t.Fatalf("rows %d, hw %q after a refused grant", c, hwOf(t, r))
	}
	// 9998 -> exactly 9999 is still allowed.
	exec(`UPDATE settings SET value = '9998' WHERE key = ?`, TillNoHighWaterSettingsKey)
	if n, err := r.GrantOrderNoTillNo(context.Background(), "m"); err != nil || n != 9999 {
		t.Fatalf("got %d, %v; want 9999", n, err)
	}
}

func TestGrantOrderNoTillNo_UnknownTillErrors(t *testing.T) {
	r, _ := grantDB(t, "grant-unknown.db")
	if n, err := r.GrantOrderNoTillNo(context.Background(), "nope"); err == nil || n != 0 {
		t.Fatalf("got %d, %v; want an error", n, err)
	}
}

func TestGrantOrderNoTillNo_FirstTillPrefixGetsGrant(t *testing.T) {
	r, exec := grantDB(t, "grant-one.db")
	exec(`INSERT INTO tills (id, name, bearer_hash, role, receipt_prefix) VALUES ('o','O','x','additional','1-'), ('e','E','y','additional','')`)
	for _, id := range []string{"o", "e"} {
		if n, err := r.GrantOrderNoTillNo(context.Background(), id); err != nil || n < 2 {
			t.Fatalf("%s: got %d, %v; want >= 2", id, n, err)
		}
	}
}

// The MAX(last) floor: a high-water mark that went back down (an older admin
// bundle restored) still never hands a granted number out twice.
func TestGrantOrderNoTillNo_HighWaterLoweredStillDistinct(t *testing.T) {
	r, exec := grantDB(t, "grant-hwlow.db")
	exec(`INSERT INTO tills (id, name, bearer_hash, role, receipt_prefix) VALUES ('a','A','x','additional','M1a2b3c4d-'), ('b','B','y','additional','Maabbccdd-')`)
	ctx := context.Background()
	a, err := r.GrantOrderNoTillNo(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE settings SET value = '1' WHERE key = ?`, TillNoHighWaterSettingsKey)
	b, err := r.GrantOrderNoTillNo(ctx, "b")
	if err != nil || b <= a {
		t.Fatalf("second grant %d after first %d with hw lowered, %v", b, a, err)
	}
}

// Round 2, M1 (ut-docs#8210): a re-joining till asking to keep T<n>- must not
// get a number the main till granted to ANOTHER till for its order letter.
func TestEnrolTillPrefix_RequestedPrefixGrantedToOtherTillIsRefused(t *testing.T) {
	for _, req := range []string{"T3-", "3-"} {
		t.Run(req, func(t *testing.T) {
			r, exec := grantDB(t, "enrol-granted-"+req+".db")
			ctx := context.Background()
			exec(`INSERT INTO tills (id, name, bearer_hash, role, receipt_prefix) VALUES ('x', 'X', 'x', 'additional', 'M1a2b3c4d-')`)
			exec(`INSERT INTO number_series (kind, series, last, period) VALUES ('order_till_no', 'x', 3, '')`)
			_, n, prefix, err := r.EnrolTillPrefix(ctx, "Y", "hy", TillRoleAdditional, req)
			if err != nil {
				t.Fatal(err)
			}
			if n == 3 || prefix == "T3-" || prefix == "3-" {
				t.Fatalf("requested %s kept number 3 granted to till x: got %d, %q", req, n, prefix)
			}
		})
	}
}

// A requested prefix whose number nobody holds (no prefix, no letter grant)
// is still kept: the M1 check refuses only numbers already granted.
func TestEnrolTillPrefix_RequestedPrefixFreeStillKept(t *testing.T) {
	r, exec := grantDB(t, "enrol-free-kept.db")
	exec(`INSERT INTO tills (id, name, bearer_hash, role, receipt_prefix) VALUES ('x', 'X', 'x', 'additional', 'M1a2b3c4d-')`)
	exec(`INSERT INTO number_series (kind, series, last, period) VALUES ('order_till_no', 'x', 3, '')`)
	_, n, prefix, err := r.EnrolTillPrefix(context.Background(), "Y", "hy", TillRoleAdditional, "T6-")
	if err != nil || n != 6 || prefix != "T6-" {
		t.Fatalf("got %d, %q, %v; want 6, T6-", n, prefix, err)
	}
}

// Round 2, L1: an ask by a till that already has its number (a numbered
// prefix, or a stored grant) must not need the write lock.
func TestGrantOrderNoTillNo_ReadOnlyFastPathNeedsNoWriteLock(t *testing.T) {
	d := openMigratedDB(t, "grant-fastpath.db")
	r := NewTillsRepo(d.DB)
	mustExec(t, d, `INSERT INTO tills (id, name, bearer_hash, role, receipt_prefix) VALUES ('num','N','x','additional','T4-'), ('g','G','y','additional','M1a2b3c4d-')`)
	mustExec(t, d, `INSERT INTO number_series (kind, series, last, period) VALUES ('order_till_no', 'g', 5, '')`)
	// Hold the write lock on another connection.
	blocker, err := d.DB.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if n, err := r.GrantOrderNoTillNo(ctx, "num"); err != nil || n != 0 {
		t.Fatalf("numbered prefix: got %d, %v; want 0, nil", n, err)
	}
	if n, err := r.GrantOrderNoTillNo(ctx, "g"); err != nil || n != 5 {
		t.Fatalf("stored grant: got %d, %v; want 5, nil", n, err)
	}
}

// Round 2 tester (ut-docs#8210): the read-only fast path must only answer
// for a real number. A stored grant below 2 or a till-1 prefix ("1-", "T1-")
// still goes through the locked path and gets a number >= 2, stored.
func TestGrantOrderNoTillNo_FastPathIgnoresTillOneAndLowGrant(t *testing.T) {
	for _, c := range []struct{ id, prefix string }{{"low", "M1a2b3c4d-"}, {"one", "1-"}, {"tone", "T1-"}} {
		t.Run(c.id, func(t *testing.T) {
			r, exec := grantDB(t, "grant-fast-low-"+c.id+".db")
			exec(`INSERT INTO tills (id, name, bearer_hash, role, receipt_prefix) VALUES (?, 'X', 'x', 'additional', ?)`, c.id, c.prefix)
			exec(`INSERT INTO number_series (kind, series, last, period) VALUES ('order_till_no', ?, 1, '')`, c.id)
			n, err := r.GrantOrderNoTillNo(context.Background(), c.id)
			if err != nil || n < 2 {
				t.Fatalf("got %d, %v; want a granted number >= 2", n, err)
			}
			again, err := r.GrantOrderNoTillNo(context.Background(), c.id)
			if err != nil || again != n {
				t.Fatalf("second ask got %d, %v; want the stored %d", again, err, n)
			}
		})
	}
}

// Round 2 tester (M1 floor): a till enrolling with no prefix of its own must
// not be given a number already granted for an order letter, even when the
// high-water mark was never raised (a main till restored from an older copy).
func TestEnrolTillPrefix_FreshTillSkipsLetterGrantedNumber(t *testing.T) {
	r, exec := grantDB(t, "enrol-fresh-skip.db")
	exec(`INSERT INTO tills (id, name, bearer_hash, role, receipt_prefix) VALUES ('x', 'X', 'x', 'additional', 'M1a2b3c4d-')`)
	exec(`INSERT INTO number_series (kind, series, last, period) VALUES ('order_till_no', 'x', 3, '')`)
	_, n, prefix, err := r.EnrolTillPrefix(context.Background(), "Y", "hy", TillRoleAdditional, "")
	if err != nil || n != 4 || prefix != "4-" {
		t.Fatalf("got %d, %q, %v; want 4, 4- (3 is till x's order letter)", n, prefix, err)
	}
}

// internal/db.ApplyReplicaIdentity deletes this key by its literal name on a
// join (L2, ut-docs#8210): renaming the constant must break this test, not
// silently leave a stale grant across shops.
func TestOrderNoTillNoKeyMatchesReplicaJoinDelete(t *testing.T) {
	if OrderNoTillNoKey != "sync.order_no_till_no" {
		t.Fatalf("OrderNoTillNoKey = %q; update the DELETE in internal/db/replica.go ApplyReplicaIdentity too", OrderNoTillNoKey)
	}
}
