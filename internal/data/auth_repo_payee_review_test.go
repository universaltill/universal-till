package data

import (
	"context"
	"strings"
	"testing"
)

// Fable review of ADR-0063 amendment 1 (ut-docs#7247, docs/code-reviews/
// 2026-11-28-adr0063-payee-fable-review.md): tests T4-T6, T9, T10, T12, T16, T17.

// T4: nobody becomes a payee.
func TestFableT4_SetUserRoleRefusesTargetPayee(t *testing.T) {
	ctx := context.Background()
	repo, _ := newAuthTestRepo(t)
	id, _ := repo.CreateUser(ctx, "ann", "Ann", "cashier")
	if err := repo.SetUserRole(ctx, nil, id, PayeeRole); err == nil {
		t.Fatal("SetUserRole to payee must be refused")
	}
	if u, _, _ := repo.GetUser(ctx, id); u.Role != "cashier" {
		t.Fatalf("role changed to %q", u.Role)
	}
}

// T5: a bundle cannot land an active / PIN-holding payee, nor flip a row to or
// from payee.
func TestFableT5_AdminBundleCannotLandLoginCapablePayee(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")
	pid, _, _ := NewAuthRepo(primary.DB).EnsurePayee(ctx, "Main Payee")
	mustExec(t, primary, `UPDATE users SET is_active=1, pin_hash='h' WHERE id=?`, pid)
	// Local cashier that the primary's bundle calls a payee, and a local payee
	// that the primary's bundle calls a cashier.
	mustExec(t, replica, `INSERT INTO users(id,username,display_name,role,is_active,pin_hash) VALUES('c1','ann','Ann','cashier',1,'hh')`)
	mustExec(t, primary, `INSERT INTO users(id,username,display_name,role,is_active,pin_hash) VALUES('c1','payee:ann','Ann','payee',1,'hh')`)
	mustExec(t, replica, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('p2','payee:zed','Zed','payee',0)`)
	mustExec(t, primary, `INSERT INTO users(id,username,display_name,role,is_active,pin_hash) VALUES('p2','zed','Zed','cashier',1,'hh')`)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatal(err)
	}
	ar := NewAuthRepo(replica.DB)
	u, ok, _ := ar.GetUser(ctx, pid)
	if !ok || u.Role != PayeeRole || u.IsActive || u.PinHash != "" {
		t.Fatalf("incoming payee must land inactive and PIN-less: %+v ok=%v", u, ok)
	}
	if c, _, _ := ar.GetUser(ctx, "c1"); c.Role != "cashier" || !c.IsActive {
		t.Fatalf("a cashier must not be turned into a payee: %+v", c)
	}
	if p, _, _ := ar.GetUser(ctx, "p2"); p.Role != PayeeRole || p.IsActive || p.PinHash != "" {
		t.Fatalf("a payee must not be turned into a cashier: %+v", p)
	}
}

// T6: payee holds no permission even with a planted grant row.
func TestFableT6_HasPermissionHardDeniesPayee(t *testing.T) {
	ctx := context.Background()
	repo, d := newAuthTestRepo(t)
	rows, err := d.DB.Query(`SELECT action FROM permission_actions`)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for rows.Next() {
		var a string
		_ = rows.Scan(&a)
		actions = append(actions, a)
	}
	rows.Close()
	if len(actions) == 0 {
		t.Fatal("no seeded actions")
	}
	// Plant a role + grants for "payee" (foreign keys may refuse; then the hard
	// deny is still what is tested).
	_, _ = d.DB.Exec(`INSERT INTO roles(role, origin) VALUES('payee','cloud')`)
	for _, a := range actions {
		_, _ = d.DB.Exec(`INSERT INTO role_permissions(role, action, granted) VALUES('payee', ?, 1)`, a)
	}
	for _, a := range actions {
		if ok, err := repo.HasPermission(ctx, PayeeRole, a); err != nil || ok {
			t.Fatalf("HasPermission(payee,%s) = %v, %v; want false", a, ok, err)
		}
	}
}

// T9: the plugin view never carries a payee.
func TestFableT9_UsersViewLeavesPayeesOut(t *testing.T) {
	ctx := context.Background()
	repo, _ := newAuthTestRepo(t)
	pid, _, _ := repo.EnsurePayee(ctx, "Sam Jones")
	cid, _ := repo.CreateUser(ctx, "ann", "Ann", "cashier")
	rows, err := repo.ListUserViewRows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seenC := false
	for _, r := range rows {
		if r.ID == pid {
			t.Fatal("users.list.v1 must not carry a payee")
		}
		seenC = seenC || r.ID == cid
	}
	if !seenC {
		t.Fatal("real users must still be listed")
	}
}

// T10: an audit failure rolls the payee back; the audit payload has no name.
func TestFableT10_EnsurePayeeAuditedIsOneTransaction(t *testing.T) {
	ctx := context.Background()
	repo, d := newAuthTestRepo(t)
	if _, _, err := repo.EnsurePayeeAudited(ctx, "Ghost", "no-such-actor", "2026-11-28T10:00:00Z"); err == nil { // fixed-date:ok never compared with the real clock
		t.Fatal("audit failure must fail the creation")
	}
	var n int
	_ = d.DB.QueryRow(`SELECT count(*) FROM users WHERE role='payee'`).Scan(&n)
	if n != 0 {
		t.Fatalf("payee rows after a failed audit = %d, want 0", n)
	}
	aid, _ := repo.CreateUser(ctx, "boss", "Boss", "admin")
	id, created, err := repo.EnsurePayeeAudited(ctx, "Sam Jones", aid, "2026-11-28T10:00:00Z") // fixed-date:ok never compared with the real clock
	if err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	var js string
	if err := d.DB.QueryRow(`SELECT data_json FROM audit_log WHERE action='tips_payee_created' AND entity_id=?`, id).Scan(&js); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(js, "Sam") {
		t.Fatalf("audit payload must not carry the name: %s", js)
	}
	// A reuse writes no second audit row.
	if _, created, _ := repo.EnsurePayeeAudited(ctx, "sam jones", aid, "2026-11-28T10:01:00Z"); created { // fixed-date:ok never compared with the real clock
		t.Fatal("reuse must not create")
	}
	_ = d.DB.QueryRow(`SELECT count(*) FROM audit_log WHERE action='tips_payee_created'`).Scan(&n)
	if n != 1 {
		t.Fatalf("audit rows = %d, want 1", n)
	}
}

// T12: join / prune keeps a ledger-referenced payee; an unreferenced one may go.
func TestFableT12_AdminBundlePruneKeepsLedgerPayee(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")
	// Same label on the main till under another id: the key must be released.
	mustExec(t, primary, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('main-sam','payee:old sam','Old Sam','payee',0)`)
	mustExec(t, replica, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('local-payee','payee:old sam','Old Sam','payee',0)`)
	mustExec(t, replica, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('unpaid','payee:unpaid','Unpaid','payee',0)`)
	mustExec(t, replica, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES('wa1','tip','','local-payee',500,'2026-01-05T10:00:00Z','')`)

	bundle, _ := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatal(err)
	}
	ar := NewAuthRepo(replica.DB)
	u, ok, _ := ar.GetUser(ctx, "local-payee")
	if !ok || u.DisplayName != "Old Sam" {
		t.Fatalf("ledger payee must survive with its name: %+v ok=%v", u, ok)
	}
	if _, ok, _ := ar.GetUser(ctx, "unpaid"); ok {
		t.Fatal("an unreferenced payee may be pruned")
	}
	if _, ok, _ := ar.GetUser(ctx, "main-sam"); !ok {
		t.Fatal("the main till's payee must arrive")
	}
	// An archived payout protects too.
	mustExec(t, replica, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('arch','payee:arch','Arch','payee',0)`)
	mustExec(t, replica, `INSERT INTO reset_batches(id, created_at) VALUES('rb1','2026-01-06T00:00:00Z')`)
	mustExec(t, replica, `INSERT INTO worker_allocations_archive(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note,reset_batch_id) VALUES('wa2','tip','','arch',100,'2026-01-05T10:00:00Z','','rb1')`)
	bundle, _ = NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := ar.GetUser(ctx, "arch"); !ok {
		t.Fatal("a payee named by an archived payout must survive")
	}
}

// T16: NFC and NFD give one row; an over-long label is refused at the repo.
func TestFableT16_PayeeNameNormalisedAndCapped(t *testing.T) {
	ctx := context.Background()
	repo, _ := newAuthTestRepo(t)
	a, _, _ := repo.EnsurePayee(ctx, "José")
	b, created, err := repo.EnsurePayee(ctx, "José")
	if err != nil || created || a != b {
		t.Fatalf("NFC/NFD: same=%v created=%v err=%v", a == b, created, err)
	}
	if _, _, err := repo.EnsurePayee(ctx, strings.Repeat("a", 81)); err == nil {
		t.Fatal("81-rune label must be refused")
	}
	if _, _, err := repo.EnsurePayee(ctx, strings.Repeat("a", 80)); err != nil {
		t.Fatalf("80-rune label: %v", err)
	}
}

// T17: a name equal to a till user's display name is refused.
func TestFableT17_PayeeNameHeldByUserRefused(t *testing.T) {
	ctx := context.Background()
	repo, d := newAuthTestRepo(t)
	_, _ = repo.CreateUser(ctx, "ann", "Ann  Lee", "cashier")
	_, _, err := repo.EnsurePayee(ctx, "ann lee")
	if err != ErrPayeeNameHeldByUser {
		t.Fatalf("err = %v, want ErrPayeeNameHeldByUser", err)
	}
	var n int
	_ = d.DB.QueryRow(`SELECT count(*) FROM users WHERE role='payee'`).Scan(&n)
	if n != 0 {
		t.Fatalf("payee rows = %d", n)
	}
}
