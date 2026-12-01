package data

import "testing"

// ut-docs#6384 (ADR-0193, migration 139): a till still on a pre-139 build keeps
// serving an admin bundle whose permission_actions holds notices.view and
// whose role_permissions grants it. A 139 replica pulling that bundle must not
// lose its renamed notifications.view grants.
func TestAdminSync_Pre139PrimaryDoesNotRevokeNotificationsView(t *testing.T) {
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")
	// shape the primary like a pre-139 main
	for _, q := range []string{
		`DELETE FROM role_permissions WHERE action = 'notifications.view'`,
		`DELETE FROM permission_actions WHERE action = 'notifications.view'`,
		`INSERT INTO permission_actions (action) VALUES ('notices.view')`,
		`INSERT INTO role_permissions (role, action, granted) VALUES ('manager', 'notices.view', 1)`,
	} {
		if _, err := primary.DB.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	pullAdmin(t, primary, replica)
	if n := countRows(t, replica, `SELECT COUNT(*) FROM role_permissions WHERE role='manager' AND action='notifications.view' AND granted=1`); n != 1 {
		t.Fatalf("manager notifications.view on the replica after a pre-139 pull = %d, want 1", n)
	}
}
