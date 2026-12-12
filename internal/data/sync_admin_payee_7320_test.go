package data

import (
	"context"
	"slices"
	"testing"
	"time"
)

// ut-docs#7320 / ADR-0063 Amendment 1: a worker the main till anonymised
// reaches another till only if that till's own payouts name them.

func payeeUserRow(t *testing.T, ar *AuthRepo, id string) (UserRow, bool) {
	t.Helper()
	u, ok, err := ar.GetUser(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return u, ok
}

// removedOnMain creates a payee on the primary, pays it there and removes it
// (anonymised in place); returns its id. The replica has pulled it live first
// when pullFirst is set.
func removedOnMain(t *testing.T, pullFirst bool) (primary, replica *SyncAdminRepo, pa, ra *AuthRepo, id, other string, rdb func(string, ...any)) {
	t.Helper()
	ctx := context.Background()
	pd := openMigratedDB(t, "primary.db")
	rd := openReplicaDB(t, "replica.db")
	pa, ra = NewAuthRepo(pd.DB), NewAuthRepo(rd.DB)
	primary, replica = NewSyncAdminRepo(pd.DB), NewSyncAdminRepo(rd.DB)
	actor, _ := pa.CreateUser(ctx, "boss", "Boss", "admin")
	id, _, _ = pa.EnsurePayee(ctx, "Sam Jones")
	other, _, _ = pa.EnsurePayee(ctx, "Ann Lee")
	if pullFirst {
		pullBundle(t, primary, replica)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	mustExec(t, pd, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES('wa-main','tip','',?,500,?,'')`, id, now)
	if deleted, err := pa.RemovePayee(ctx, id, actor, now); err != nil || deleted {
		t.Fatalf("main remove: deleted=%v err=%v, want anonymised", deleted, err)
	}
	rdb = func(q string, args ...any) { mustExec(t, rd, q, args...) }
	return
}

func TestApplyAdmin_RemovedPayee_7320(t *testing.T) {
	ctx := context.Background()
	t.Run("a unnamed, no local row: absent", func(t *testing.T) {
		primary, replica, _, ra, id, other, _ := removedOnMain(t, false)
		pullBundle(t, primary, replica)
		if _, ok := payeeUserRow(t, ra, id); ok {
			t.Fatal("a removed payee this till never paid must not land")
		}
		// d: another payee is unaffected, inactive and PIN-less.
		u, ok := payeeUserRow(t, ra, other)
		if !ok || u.IsActive || u.PinHash != "" {
			t.Fatalf("other payee: %+v ok=%v", u, ok)
		}
	})
	t.Run("b unnamed, local live copy: deleted", func(t *testing.T) {
		primary, replica, _, ra, id, _, _ := removedOnMain(t, true)
		if _, ok := payeeUserRow(t, ra, id); !ok {
			t.Fatal("fixture: the live copy should exist before the removal bundle")
		}
		pullBundle(t, primary, replica)
		if _, ok := payeeUserRow(t, ra, id); ok {
			t.Fatal("the local copy must be pruned")
		}
	})
	t.Run("b2 landed shell and kept mark: deleted, mark cleared", func(t *testing.T) {
		primary, replica, _, ra, id, _, rdb := removedOnMain(t, false)
		rdb(`INSERT INTO users(id,username,display_name,role,is_active) VALUES(?,?,?,'payee',0)`, id, removedPayeeUsername(id), "~"+id[:6])
		rdb(`INSERT INTO payee_kept_local(user_id) VALUES(?)`, id)
		pullBundle(t, primary, replica)
		if _, ok := payeeUserRow(t, ra, id); ok {
			t.Fatal("the landed shell must be pruned")
		}
		var n int
		if err := ra.db.QueryRow(`SELECT count(*) FROM payee_kept_local WHERE user_id = ?`, id).Scan(&n); err != nil || n != 0 {
			t.Fatalf("kept mark not cleared: n=%d err=%v", n, err)
		}
	})
	for _, table := range []string{"worker_allocations", "worker_allocations_archive"} {
		t.Run("c named by "+table+": kept, retired, inactive", func(t *testing.T) {
			primary, replica, _, ra, id, _, rdb := removedOnMain(t, false)
			now := time.Now().UTC().Format(time.RFC3339)
			if table == "worker_allocations" {
				rdb(`INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES('wa-f','tip','',?,500,?,'')`, id, now)
			} else {
				rdb(`INSERT INTO reset_batches(id,created_at) VALUES('b1',?)`, now)
				rdb(`INSERT INTO worker_allocations_archive(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note,reset_batch_id) VALUES('wa-f','tip','',?,500,?,'','b1')`, id, now)
			}
			pullBundle(t, primary, replica)
			u, ok := payeeUserRow(t, ra, id)
			if !ok || !IsRetiredPayee(u) || u.IsActive || u.PinHash != "" {
				t.Fatalf("named row must stay retired, inactive, PIN-less: %+v ok=%v", u, ok)
			}
			// A second pull keeps it.
			pullBundle(t, primary, replica)
			if _, ok := payeeUserRow(t, ra, id); !ok {
				t.Fatal("a named row must never be pruned")
			}
		})
	}
	t.Run("e ChangedUserIDs equal to the bundle without the removed row", func(t *testing.T) {
		primary, replica, _, _, id, _, _ := removedOnMain(t, false)
		b, err := primary.DumpAdmin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		res, err := replica.ApplyAdminWithResult(ctx, wireTrip(t, b))
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(res.ChangedUserIDs, id) {
			t.Fatalf("ChangedUserIDs names the dropped payee: %v", res.ChangedUserIDs)
		}
	})
	t.Run("flip: a local non-payee with that id is left alone", func(t *testing.T) {
		primary, replica, _, ra, id, _, rdb := removedOnMain(t, false)
		rdb(`INSERT INTO users(id,username,display_name,role,is_active) VALUES(?,'localcashier','Local','cashier',1)`, id)
		pullBundle(t, primary, replica)
		u, ok := payeeUserRow(t, ra, id)
		if !ok || u.Role != "cashier" {
			t.Fatalf("the local login must survive: %+v ok=%v", u, ok)
		}
	})
}

func TestApplyAdmin_RemovedPayee_LedgerReadError(t *testing.T) {
	ctx := context.Background()
	primary, replica, _, ra, id, other, rdb := removedOnMain(t, false)
	rdb(`DROP TABLE worker_allocations_archive`)
	b, err := primary.DumpAdmin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := replica.ApplyAdminWithResult(ctx, wireTrip(t, b)); err == nil {
		t.Fatal("a ledger read error must fail the apply")
	}
	if _, ok := payeeUserRow(t, ra, id); ok {
		t.Fatal("nothing may land when the apply rolled back")
	}
	if _, ok := payeeUserRow(t, ra, other); ok {
		t.Fatal("users must be unchanged after the rolled-back apply")
	}
}
