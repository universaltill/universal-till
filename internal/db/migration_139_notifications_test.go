package db

import "testing"

// ut-docs#6384 (ADR-0193): migration 139 turns cloud_notices into
// notifications without losing a row, and renames notices.view to
// notifications.view keeping every grant.

func TestMigration139_CopiesCloudNoticesAndRenamesPermission(t *testing.T) {
	d, path := openAtPreMigrationSchema(t, 139, "m139.db")

	ins := `INSERT INTO cloud_notices (id, rev, sender_kind, sender_name, severity, lang, title, body, link_json, starts_at, expires_at, created_at, received_at, read_at, acked_at)
 VALUES (?, ?, 'platform', 'Example Sender', ?, 'en', ?, 'Body', ?, '2026-01-01T00:00:00.000000Z', '2999-01-01T00:00:00.000000Z', '2026-01-01T00:00:00.000000Z', '2026-01-01T00:00:01.000000Z', ?, ?)`
	rows := [][]any{
		{"n-read", 2, "info", "Read one", "", "2026-01-02T00:00:00.000000Z", nil},
		{"n-crit", 1, "critical", "Critical one", "", nil, "2026-01-03T00:00:00.000000Z"},
		{"n-link", 1, "important", "Linked one", `{"kind":"route","route":"/notices"}`, nil, nil},
	}
	for _, r := range rows {
		if _, err := d.DB.Exec(ins, r...); err != nil {
			t.Fatal(err)
		}
	}
	// a custom role granted and one revoked
	for _, q := range []string{
		`INSERT INTO roles (role) VALUES ('role_yes')`, `INSERT INTO roles (role) VALUES ('role_no')`,
		`INSERT INTO role_permissions (role, action, granted) VALUES ('role_yes','notices.view',1)`,
		`INSERT INTO role_permissions (role, action, granted) VALUES ('role_no','notices.view',0)`,
	} {
		if _, err := d.DB.Exec(q); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	d.Close()

	d2, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d2.Close()

	var n int
	if err := d2.DB.QueryRow(`SELECT COUNT(*) FROM notifications WHERE source='cloud_notice' AND kind='cloud.notice' AND required_permission='notifications.view' AND id IN ('n-read','n-crit','n-link')`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("copied cloud rows = %d (err %v), want 3", n, err)
	}
	var link, sev string
	var rd, ak *string
	if err := d2.DB.QueryRow(`SELECT link_json, severity, read_at, acked_at FROM notifications WHERE id='n-link'`).Scan(&link, &sev, &rd, &ak); err != nil {
		t.Fatal(err)
	}
	if link != `{"kind":"route","route":"/notices"}` || sev != "important" || rd != nil || ak != nil {
		t.Fatalf("n-link = %q %q %v %v", link, sev, rd, ak)
	}
	var readAt string
	if err := d2.DB.QueryRow(`SELECT read_at FROM notifications WHERE id='n-read'`).Scan(&readAt); err != nil || readAt != "2026-01-02T00:00:00.000000Z" {
		t.Fatalf("n-read read_at = %q (%v)", readAt, err)
	}

	for _, name := range []string{"cloud_notices", "idx_cloud_notices_expires"} {
		if err := d2.DB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, name).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s still present (%d, %v)", name, n, err)
		}
	}
	for _, name := range []string{"notifications", "idx_notifications_kind_key", "idx_notifications_expires", "idx_notifications_badge"} {
		if err := d2.DB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, name).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s missing (%d, %v)", name, n, err)
		}
	}

	grant := func(role, action string) (int, bool) {
		var g int
		err := d2.DB.QueryRow(`SELECT granted FROM role_permissions WHERE role=? AND action=?`, role, action).Scan(&g)
		return g, err == nil
	}
	for _, role := range []string{"admin", "manager", "super_admin"} {
		if g, ok := grant(role, "notifications.view"); !ok || g != 1 {
			t.Fatalf("%s notifications.view = %d,%v want 1", role, g, ok)
		}
	}
	if _, ok := grant("cashier", "notifications.view"); ok {
		t.Fatal("cashier must not hold notifications.view")
	}
	if g, ok := grant("role_yes", "notifications.view"); !ok || g != 1 {
		t.Fatalf("role_yes = %d want 1", g)
	}
	if g, ok := grant("role_no", "notifications.view"); !ok || g != 0 {
		t.Fatalf("role_no = %d want 0", g)
	}
	for _, tbl := range []string{"role_permissions", "permission_actions"} {
		if err := d2.DB.QueryRow(`SELECT COUNT(*) FROM ` + tbl + ` WHERE action='notices.view'`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s still has notices.view (%d, %v)", tbl, n, err)
		}
	}
	if err := d2.DB.QueryRow(`SELECT COUNT(*) FROM permission_actions WHERE action='notifications.view'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("notifications.view action rows = %d, want 1", n)
	}
	d2.Close()

	// re-open is a no-op
	d3, err := Open(path)
	if err != nil {
		t.Fatalf("re-Open: %v", err)
	}
	defer d3.Close()
	if err := d3.DB.QueryRow(`SELECT COUNT(*) FROM notifications`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("after re-open rows = %d (%v), want 3", n, err)
	}
}
