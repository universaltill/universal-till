package data

import (
	"context"
	"slices"
	"testing"
)

// ut-docs#2758 (ADR-0115 §3 amendment): an additional till learns that a
// user's sign-in changed only through the admin pull, so ApplyAdminWithResult
// reports the users whose pin_hash, is_active or role differ from the bundle,
// or that the bundle no longer has. The pages layer revokes their sessions.
func TestApplyAdminWithResult_ReportsUsersWhoseSignInChanged(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")
	for _, u := range []string{
		`('u-pin', 'pinny', 'Pin Person', 'hash-old', 'cashier', 1)`,
		`('u-act', 'actor', 'Act Person', 'hash-a', 'cashier', 1)`,
		`('u-role', 'roley', 'Role Person', 'hash-r', 'cashier', 1)`,
		`('u-name', 'namey', 'Name Person', 'hash-n', 'cashier', 1)`,
		`('u-same', 'samey', 'Same Person', 'hash-s', 'cashier', 1)`,
		`('u-gone', 'goney', 'Gone Person', 'hash-g', 'cashier', 1)`,
	} {
		mustExec(t, primary, `INSERT INTO users (id, username, display_name, pin_hash, role, is_active) VALUES `+u)
	}
	apply := func() AdminApplyResult {
		t.Helper()
		b, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		res, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, b))
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	first := apply()
	// The first pull of a fresh replica creates rows; the pin/role/active of
	// brand-new rows is not a change to anyone's session.
	if len(first.ChangedUserIDs) != 0 {
		t.Fatalf("first pull ChangedUserIDs = %v, want none", first.ChangedUserIDs)
	}
	if again := apply(); len(again.ChangedUserIDs) != 0 {
		t.Fatalf("a pull with no user change ChangedUserIDs = %v, want none", again.ChangedUserIDs)
	}

	mustExec(t, primary, `UPDATE users SET pin_hash = 'hash-new' WHERE id = 'u-pin'`)
	mustExec(t, primary, `UPDATE users SET is_active = 0 WHERE id = 'u-act'`)
	mustExec(t, primary, `UPDATE users SET role = 'manager' WHERE id = 'u-role'`)
	mustExec(t, primary, `UPDATE users SET username = 'renamed', display_name = 'Renamed Person' WHERE id = 'u-name'`)
	mustExec(t, primary, `DELETE FROM users WHERE id = 'u-gone'`)

	got := slices.Clone(apply().ChangedUserIDs)
	slices.Sort(got)
	want := []string{"u-act", "u-gone", "u-pin", "u-role"}
	if !slices.Equal(got, want) {
		t.Fatalf("ChangedUserIDs = %v, want %v (u-name is a display change, u-same unchanged)", got, want)
	}
}

// Combined review of ut-docs#2758: deleteMissing retires an FK-blocked user
// in place (is_active = 0, username mangled) instead of deleting it, so that
// row stays on this till while the bundle never carries it again. It can no
// longer sign in; listing it as "removed" on every later apply would revoke
// and audit `user_sessions_revoked_by_pull` for it on every admin change,
// forever. Only a local row that can still sign in (active) counts.
func TestChangedUserSignIns_RetiredRowAbsentFromBundleIsNotAChange(t *testing.T) {
	ctx := context.Background()
	replica := openReplicaDB(t, "replica.db")
	mustExec(t, replica, `INSERT INTO users (id, username, display_name, pin_hash, role, is_active) VALUES
		('u-retired', 'old~u-retired', 'Retired', 'hash-x', 'cashier', 0),
		('u-live', 'live', 'Live', 'hash-l', 'cashier', 1)`)
	tx, err := replica.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// The bundle carries the seeded users unchanged, but neither row above:
	// u-live was removed on the main till (a change), u-retired was retired
	// by an earlier pull.
	rows, err := tx.QueryContext(ctx, `SELECT id, pin_hash, role, is_active FROM users WHERE id NOT IN ('u-retired', 'u-live')`)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := scanGeneric(rows)
	rows.Close()
	if err != nil {
		t.Fatal(err)
	}
	got, err := changedUserSignIns(ctx, tx, recs, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"u-live"}; !slices.Equal(got, want) {
		t.Fatalf("changedUserSignIns = %v, want %v (an inactive retired row is not a sign-in change)", got, want)
	}
}
