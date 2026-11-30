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
