package data

import (
	"context"
	"testing"
)

// ut-docs#7319 (F9): Remove payee stores a language-neutral code, never text in
// the acting admin's language; readers decide by the username marker.

func TestRemovePayee_StoresNeutralCode(t *testing.T) {
	ctx := context.Background()
	ar, d := newAuthTestRepo(t)
	actor := seedActor(t, ar)
	id, _, _ := ar.EnsurePayee(ctx, "Sam Jones")
	mustExec(t, d, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES('wa1','tip','',?,500,'2026-01-05T10:00:00Z','')`, id)
	if deleted, err := ar.RemovePayee(ctx, id, actor, t7306Now); err != nil || deleted {
		t.Fatalf("remove: deleted=%v err=%v", deleted, err)
	}
	u, ok, _ := ar.GetUser(ctx, id)
	if !ok {
		t.Fatal("row must be kept")
	}
	if want := "~" + id[:6]; u.DisplayName != want {
		t.Fatalf("display_name = %q, want the neutral code %q", u.DisplayName, want)
	}
	if !IsRemovedPayee(u) {
		t.Fatalf("row must read as a removed payee: %+v", u)
	}
}

func TestRemovedPayeeCode_ShortId(t *testing.T) {
	if got := RemovedPayeeCode("abc"); got != "abc" {
		t.Fatalf("short id: %q", got)
	}
	if got := RemovedPayeeCode("abcdefghi"); got != "abcdef" {
		t.Fatalf("long id: %q", got)
	}
	if got := RemovedPayeeStoredName("abcdefghi"); got != "~abcdef" {
		t.Fatalf("stored name: %q", got)
	}
}

// AC5 (data side): the follower receives the neutral code and still recognises
// the row as removed from its username, whatever the stored text says.
func TestRemovedPayee_BundleCarriesCodeAndMarker(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")
	pa, ra := NewAuthRepo(primary.DB), NewAuthRepo(replica.DB)
	actor, _ := pa.CreateUser(ctx, "boss", "Boss", "admin")
	ann, _, _ := pa.EnsurePayee(ctx, "Ann Lee")
	mustExec(t, primary, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES('wa1','tip','',?,500,'2026-01-05T10:00:00Z','')`, ann)
	if _, err := pa.RemovePayee(ctx, ann, actor, t7306Now); err != nil {
		t.Fatal(err)
	}
	// This till paid the worker too: the row is kept (ut-docs#7320).
	mustExec(t, replica, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES('wa2','tip','',?,500,'2026-01-05T10:00:00Z','')`, ann)
	pullBundle(t, NewSyncAdminRepo(primary.DB), NewSyncAdminRepo(replica.DB))
	u, ok, _ := ra.GetUser(ctx, ann)
	if !ok || u.DisplayName != "~"+ann[:6] || !IsRemovedPayee(u) {
		t.Fatalf("follower row: %+v ok=%v", u, ok)
	}
}
