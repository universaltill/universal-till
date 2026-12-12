package data

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// ut-docs#7306 fix round after the Fable review (F1, F5, F8).

func pullBundle(t *testing.T, primary, replica *SyncAdminRepo) {
	t.Helper()
	b, err := primary.DumpAdmin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := replica.ApplyAdminWithResult(context.Background(), wireTrip(t, b)); err != nil {
		t.Fatal(err)
	}
}

// F1: the main till deletes a payee it never paid; a till that did pay the
// worker keeps the row, retired (key released, out of the payout list), and
// can Remove it itself: the name is anonymised there.
func TestF1_MainRemovesFollowerHasPayouts_FollowerRetiresAndRemoves(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")
	pa, ra := NewAuthRepo(primary.DB), NewAuthRepo(replica.DB)
	actor, _ := pa.CreateUser(ctx, "boss", "Boss", "admin")
	id, _, _ := pa.EnsurePayee(ctx, "Sam Jones")
	pullBundle(t, NewSyncAdminRepo(primary.DB), NewSyncAdminRepo(replica.DB))
	mustExec(t, replica, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES('wa1','tip','',?,500,'2026-01-05T10:00:00Z','')`, id)

	if deleted, err := pa.RemovePayee(ctx, id, actor, t7306Now); err != nil || !deleted {
		t.Fatalf("main: deleted=%v err=%v", deleted, err)
	}
	pullBundle(t, NewSyncAdminRepo(primary.DB), NewSyncAdminRepo(replica.DB))

	u, ok, _ := ra.GetUser(ctx, id)
	if !ok || !IsRetiredPayee(u) || u.DisplayName != "Sam Jones" {
		t.Fatalf("follower row must be kept and retired: %+v ok=%v", u, ok)
	}
	all, _ := ra.ListUsers(ctx)
	for _, w := range PayoutWorkers(all) {
		if w.ID == id {
			t.Fatal("a retired row must not be a payout target")
		}
	}
	if _, found, _ := ra.FindPayee(ctx, "Sam Jones"); found {
		t.Fatal("the key must be free for reuse")
	}
	deleted, err := ra.RemovePayee(ctx, id, actor, t7306Now)
	if err != nil || deleted {
		t.Fatalf("follower remove: deleted=%v err=%v, want anonymised", deleted, err)
	}
	u, _, _ = ra.GetUser(ctx, id)
	if u.DisplayName != "~"+id[:6] || strings.Contains(strings.ToLower(u.Username), "sam") {
		t.Fatalf("name not anonymised on the follower: %+v", u)
	}
	// Pulled again: stays as it is, no error.
	pullBundle(t, NewSyncAdminRepo(primary.DB), NewSyncAdminRepo(replica.DB))
	if u2, _, _ := ra.GetUser(ctx, id); u2.DisplayName != u.DisplayName {
		t.Fatalf("a later pull changed the row: %+v", u2)
	}
}

// F5: Remove (anonymise) and Correct on the main till reach a follower with
// the admin bundle.
func TestF5_BundlePropagatesRemoveAndCorrect(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")
	pa, ra := NewAuthRepo(primary.DB), NewAuthRepo(replica.DB)
	actor, _ := pa.CreateUser(ctx, "boss", "Boss", "admin")
	sam, _, _ := pa.EnsurePayee(ctx, "Sam Jonse")
	ann, _, _ := pa.EnsurePayee(ctx, "Ann Lee")
	mustExec(t, primary, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES('wa1','tip','',?,500,'2026-01-05T10:00:00Z','')`, ann)
	pullBundle(t, NewSyncAdminRepo(primary.DB), NewSyncAdminRepo(replica.DB))

	// This till paid Ann too, so the removal reaches it as a retired row (ut-docs#7320).
	mustExec(t, replica, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES('wa2','tip','',?,500,'2026-01-05T10:00:00Z','')`, ann)
	if _, err := pa.CorrectPayeeName(ctx, sam, "Sam Jones", actor, t7306Now); err != nil {
		t.Fatal(err)
	}
	if _, err := pa.RemovePayee(ctx, ann, actor, t7306Now); err != nil {
		t.Fatal(err)
	}
	pullBundle(t, NewSyncAdminRepo(primary.DB), NewSyncAdminRepo(replica.DB))

	if u, _, _ := ra.GetUser(ctx, sam); u.DisplayName != "Sam Jones" || u.Username != "payee:sam jones" {
		t.Fatalf("correction did not reach the follower: %+v", u)
	}
	if u, _, _ := ra.GetUser(ctx, ann); u.DisplayName != "~"+ann[:6] || !IsRetiredPayee(u) {
		t.Fatalf("anonymisation did not reach the follower: %+v", u)
	}
}

// M5b: Correct name is refused on a retired row (removed, or join-kept).
func TestM5b_CorrectPayeeNameRefusedOnRetiredRow(t *testing.T) {
	ctx := context.Background()
	ar, d := newAuthTestRepo(t)
	actor := seedActor(t, ar)
	id, _, _ := ar.EnsurePayee(ctx, "Sam Jones")
	mustExec(t, d, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES('wa1','tip','',?,500,'2026-01-05T10:00:00Z','')`, id)
	if _, err := ar.RemovePayee(ctx, id, actor, t7306Now); err != nil {
		t.Fatal(err)
	}
	if _, err := ar.CorrectPayeeName(ctx, id, "Samuel Jones", actor, t7306Now); !errors.Is(err, ErrPayeeRetired) {
		t.Fatalf("correct on a removed row: %v, want ErrPayeeRetired", err)
	}
	mustExec(t, d, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('kept1','payee:kim~kept1','Kim','payee',0)`)
	if _, err := ar.CorrectPayeeName(ctx, "kept1", "Kimberly", actor, t7306Now); !errors.Is(err, ErrPayeeRetired) {
		t.Fatalf("correct on a join-kept row: %v, want ErrPayeeRetired", err)
	}
}

// F8: a name whose key reads as retired is refused.
func TestF8_RetiredShapedNamesRefused(t *testing.T) {
	ctx := context.Background()
	ar, _ := newAuthTestRepo(t)
	actor := seedActor(t, ar)
	if _, _, err := ar.EnsurePayee(ctx, "~abc123"); !errors.Is(err, ErrPayeeNameInvalid) {
		t.Fatalf("create with a ~ prefix: %v, want ErrPayeeNameInvalid", err)
	}
	if _, _, err := ar.FindPayee(ctx, "~abc123"); !errors.Is(err, ErrPayeeNameInvalid) {
		t.Fatalf("find with a ~ prefix: %v, want ErrPayeeNameInvalid", err)
	}
	id, _, _ := ar.EnsurePayee(ctx, "Ann Lee")
	if _, err := ar.CorrectPayeeName(ctx, id, "~x", actor, t7306Now); !errors.Is(err, ErrPayeeNameInvalid) {
		t.Fatalf("correct to a ~ prefix: %v", err)
	}
	if _, err := ar.CorrectPayeeName(ctx, id, "Ann~"+id, actor, t7306Now); !errors.Is(err, ErrPayeeNameInvalid) {
		t.Fatalf("correct to name~own-id: %v, want ErrPayeeNameInvalid", err)
	}
	if u, _, _ := ar.GetUser(ctx, id); u.DisplayName != "Ann Lee" || IsRetiredPayee(u) {
		t.Fatalf("a refused correction changed the row: %+v", u)
	}
}

const n1Alloc = `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES(?,'tip','',?,500,'2026-01-05T10:00:00Z','')`

// N1 (Fable re-check P1, P1b): the main till itself holds a retired row, so
// its bundle carries it. A follower must not treat that row as its own kept
// row: Remove there would be undone by the next pull. Only a row the bundle
// lacks is marked as kept locally.
func TestN1_BundleCarriedRetiredRowIsNotKeptLocal(t *testing.T) {
	ctx := context.Background()
	for _, followerPaid := range []bool{true, false} {
		primary := openMigratedDB(t, "primary.db")
		replica := openReplicaDB(t, "replica.db")
		ra := NewAuthRepo(replica.DB)
		mustExec(t, primary, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('kept1','payee:kim~kept1','Kim','payee',0)`)
		mustExec(t, primary, n1Alloc, "wa0", "kept1")
		if followerPaid {
			mustExec(t, replica, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('kept1','payee:kim~kept1','Kim','payee',0)`)
			mustExec(t, replica, n1Alloc, "wa1", "kept1")
		}
		pullBundle(t, NewSyncAdminRepo(primary.DB), NewSyncAdminRepo(replica.DB))
		pullBundle(t, NewSyncAdminRepo(primary.DB), NewSyncAdminRepo(replica.DB))
		u, ok, _ := ra.GetUser(ctx, "kept1")
		if !ok || !IsRetiredPayee(u) {
			t.Fatalf("paid=%v: follower row must exist and be retired: %+v ok=%v", followerPaid, u, ok)
		}
		if kept, err := ra.PayeeKeptLocal(ctx, "kept1"); err != nil || kept {
			t.Fatalf("paid=%v: a row the bundle carries must not be kept-local (kept=%v err=%v)", followerPaid, kept, err)
		}
		mp, _ := ra.ManagedPayees(ctx)
		for _, m := range mp {
			if m.ID == "kept1" && m.KeptLocal {
				t.Fatalf("paid=%v: card must not offer Remove for a carried row", followerPaid)
			}
		}
	}
}

// N1: a row the bundle lacks is marked; a bundle that carries it again clears
// the mark; Remove that deletes the row drops the mark.
func TestN1_KeptLocalMarkSetClearedAndDropped(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")
	ra := NewAuthRepo(replica.DB)
	mustExec(t, replica, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('paid1','payee:sam','Sam','payee',0),('old1','payee:ann~old1','Ann','payee',0)`)
	mustExec(t, replica, n1Alloc, "wa1", "paid1")
	mustExec(t, replica, n1Alloc, "wa2", "old1") // retired by an earlier build: no mark yet
	pullBundle(t, NewSyncAdminRepo(primary.DB), NewSyncAdminRepo(replica.DB))
	for _, id := range []string{"paid1", "old1"} {
		if kept, _ := ra.PayeeKeptLocal(ctx, id); !kept {
			t.Fatalf("%s: a retired row the bundle lacks must be marked", id)
		}
	}
	// The main till now carries paid1 (it was created there): mark cleared.
	mustExec(t, primary, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('paid1','payee:sam','Sam','payee',0)`)
	pullBundle(t, NewSyncAdminRepo(primary.DB), NewSyncAdminRepo(replica.DB))
	if kept, _ := ra.PayeeKeptLocal(ctx, "paid1"); kept {
		t.Fatal("mark must clear when the bundle carries the id")
	}
	if kept, _ := ra.PayeeKeptLocal(ctx, "old1"); !kept {
		t.Fatal("old1 is still absent from the bundle")
	}
	// Unpaid kept row: Remove deletes it and the mark goes with it.
	mustExec(t, replica, `DELETE FROM worker_allocations WHERE id='wa2'`)
	if deleted, err := ra.RemovePayee(ctx, "old1", "system", t7306Now); err != nil || !deleted {
		t.Fatalf("remove: deleted=%v err=%v", deleted, err)
	}
	if kept, _ := ra.PayeeKeptLocal(ctx, "old1"); kept {
		t.Fatal("mark must go with a deleted row")
	}
}

// N4: the retire rule matches the "~<id>" suffix exactly: "_" and "%" in an id
// are not wildcards (Fable re-check P5).
func TestN4_RetireSuffixMatchIsExact(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")
	ra := NewAuthRepo(replica.DB)
	mustExec(t, replica, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('a_c','payee:x~abc','X','payee',0)`)
	mustExec(t, replica, n1Alloc, "wa1", "a_c")
	pullBundle(t, NewSyncAdminRepo(primary.DB), NewSyncAdminRepo(replica.DB))
	u, ok, _ := ra.GetUser(ctx, "a_c")
	if !ok || !IsRetiredPayee(u) {
		t.Fatalf("a row whose key does not end in its own id must be retired: %+v ok=%v", u, ok)
	}
}
