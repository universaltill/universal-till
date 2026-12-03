package data

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// ut-docs#7247 / ADR-0063 amendment 1: a payee is a users row that can
// never log in and has no permissions; it exists only as a payout target.

func TestAuthRepo_EnsurePayee_CreatesInertUser(t *testing.T) {
	ctx := context.Background()
	repo, _ := newAuthTestRepo(t)

	id, created, err := repo.EnsurePayee(ctx, "  Sam  Jones ")
	if err != nil || !created || id == "" {
		t.Fatalf("EnsurePayee: id=%q created=%v err=%v", id, created, err)
	}
	u, ok, _ := repo.GetUser(ctx, id)
	if !ok || u.Role != PayeeRole || u.IsActive || u.PinHash != "" || u.DisplayName != "Sam Jones" {
		t.Fatalf("payee must be inactive, PIN-less, role payee: %+v", u)
	}
	// Same label (any case/spacing) reuses the row.
	id2, created2, err := repo.EnsurePayee(ctx, "sam jones")
	if err != nil || created2 || id2 != id {
		t.Fatalf("repeat: id=%q created=%v err=%v", id2, created2, err)
	}
	// Never a login candidate, never granted anything.
	login, _ := repo.ListActiveUsersWithPIN(ctx)
	for _, l := range login {
		if l.ID == id {
			t.Fatal("payee listed as login candidate")
		}
	}
	if ok, _ := repo.HasPermission(ctx, PayeeRole, "sale"); ok {
		t.Fatal("payee role must hold no permission")
	}
}

func TestAuthRepo_EnsurePayee_RejectsEmptyLabel(t *testing.T) {
	repo, _ := newAuthTestRepo(t)
	if _, _, err := repo.EnsurePayee(context.Background(), " \t "); err == nil {
		t.Fatal("empty label must be refused")
	}
}

func TestAuthRepo_PayeeCannotBeMadeLoginCapable(t *testing.T) {
	ctx := context.Background()
	repo, d := newAuthTestRepo(t)
	id, _, _ := repo.EnsurePayee(ctx, "Sam")

	if err := repo.SetUserPIN(ctx, id, "hash"); err == nil {
		t.Fatal("SetUserPIN on a payee must fail")
	}
	if err := repo.SetUserActive(ctx, id, true); err == nil {
		t.Fatal("SetUserActive on a payee must fail")
	}
	if err := repo.SetUserRole(ctx, nil, id, "admin"); err == nil {
		t.Fatal("SetUserRole on a payee must fail")
	}
	tx, _ := d.DB.BeginTx(ctx, nil)
	defer tx.Rollback()
	if err := repo.SetUserPINTx(ctx, tx, id, "hash"); err == nil {
		t.Fatal("SetUserPINTx on a payee must fail")
	}
	if _, err := repo.SetUserActiveGuarded(ctx, tx, id, true); err == nil {
		t.Fatal("SetUserActiveGuarded on a payee must fail")
	}
	if _, err := repo.SetUserRoleGuarded(ctx, tx, id, "admin"); err == nil {
		t.Fatal("SetUserRoleGuarded on a payee must fail")
	}
	// Nothing may create a payee-role row or turn one into something else
	// through the sync mirror either.
	if err := repo.MirrorUser(ctx, UserRow{ID: id, Username: "x", DisplayName: "x", Role: "admin", PinHash: "h", IsActive: true}); err == nil {
		t.Fatal("MirrorUser over a payee must fail")
	}
	if err := repo.MirrorUser(ctx, UserRow{ID: "n1", Username: "n1", DisplayName: "n", Role: PayeeRole, IsActive: true}); err == nil {
		t.Fatal("MirrorUser must refuse role payee")
	}
	if err := repo.CreateUserWithID(ctx, tx, "n2", "n2", "n", PayeeRole); err == nil {
		t.Fatal("CreateUserWithID must refuse role payee")
	}
	if _, err := repo.CreateUser(ctx, "n3", "n", PayeeRole); err == nil {
		t.Fatal("CreateUser must refuse role payee")
	}
	u, _, _ := repo.GetUser(ctx, id)
	if u.IsActive || u.PinHash != "" || u.Role != PayeeRole {
		t.Fatalf("payee changed: %+v", u)
	}
}

// Review finding (plugins-wire2): the "payee:" username prefix is the payee
// key, so no other write path may give it to a login-capable user, and a
// payee's own row may not be renamed (EnsurePayee would then mint a second
// payee for the same label).
func TestAuthRepo_PayeeUsernamePrefixIsReserved(t *testing.T) {
	ctx := context.Background()
	repo, d := newAuthTestRepo(t)
	id, _, _ := repo.EnsurePayee(ctx, "Sam")

	if _, err := repo.CreateUser(ctx, "payee:sam2", "n", "cashier"); err == nil {
		t.Fatal("CreateUser must refuse a payee: username")
	}
	if _, err := repo.CreateUser(ctx, "Payee:Sam3", "n", "cashier"); err == nil {
		t.Fatal("CreateUser must refuse a payee: username in any case")
	}
	if err := repo.MirrorUser(ctx, UserRow{ID: "m1", Username: "payee:x", DisplayName: "n", Role: "cashier", IsActive: true}); err == nil {
		t.Fatal("MirrorUser must refuse a payee: username")
	}
	real, err := repo.CreateUser(ctx, "ann", "Ann", "cashier")
	if err != nil {
		t.Fatal(err)
	}
	tx, _ := d.DB.BeginTx(ctx, nil)
	defer tx.Rollback()
	if err := repo.CreateUserWithID(ctx, tx, "n9", "payee:y", "n", "cashier"); err == nil {
		t.Fatal("CreateUserWithID must refuse a payee: username")
	}
	taken := "payee:ann"
	if err := repo.UpdateUserProfile(ctx, tx, real, &taken, nil); err == nil {
		t.Fatal("UpdateUserProfile must refuse renaming a user to a payee: username")
	}
	renamed, display := "sam", "Sam Admin"
	if err := repo.UpdateUserProfile(ctx, tx, id, &renamed, &display); err == nil {
		t.Fatal("UpdateUserProfile on a payee must fail")
	}
}

// FindPayee is the read-only half of EnsurePayee (a till that follows a main
// till never creates a users row of its own).
func TestAuthRepo_FindPayee(t *testing.T) {
	ctx := context.Background()
	repo, _ := newAuthTestRepo(t)
	if _, found, err := repo.FindPayee(ctx, "Sam Jones"); err != nil || found {
		t.Fatalf("no payee yet: found=%v err=%v", found, err)
	}
	id, _, _ := repo.EnsurePayee(ctx, "Sam Jones")
	got, found, err := repo.FindPayee(ctx, " sam  JONES ")
	if err != nil || !found || got != id {
		t.Fatalf("FindPayee: id=%q found=%v err=%v, want %q", got, found, err, id)
	}
	var n int
	_ = repo.db.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE role = 'payee'`).Scan(&n)
	if n != 1 {
		t.Fatalf("FindPayee must not create: %d payee rows", n)
	}
}

// ut-docs#7312: a login user holding the key payee:<name> is a typed refusal,
// from both Find and Ensure (fail closed: nothing is reused or created).
func TestAuthRepo_PayeeKeyHeldByLogin_7312(t *testing.T) {
	ctx := context.Background()
	repo, _ := newAuthTestRepo(t)
	if _, err := repo.db.ExecContext(ctx, `INSERT INTO users (id, username, display_name, role, is_active) VALUES ('w2', 'payee:sam jones', 'Other', 'cashier', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, found, err := repo.FindPayee(ctx, "Sam Jones"); found || !errors.Is(err, ErrPayeeKeyHeldByLogin) {
		t.Fatalf("FindPayee: found=%v err=%v, want ErrPayeeKeyHeldByLogin", found, err)
	}
	if _, created, err := repo.EnsurePayee(ctx, "Sam Jones"); created || !errors.Is(err, ErrPayeeKeyHeldByLogin) {
		t.Fatalf("EnsurePayee: created=%v err=%v, want ErrPayeeKeyHeldByLogin", created, err)
	}
}

// ---- ut-docs#7310: write-through support ----

func TestMirrorPayee_InsertsInactivePinlessPayee(t *testing.T) {
	ctx := context.Background()
	repo, _ := newAuthTestRepo(t)
	if err := repo.MirrorPayee(ctx, "p-main-1", "  Sam  Jones "); err != nil {
		t.Fatalf("MirrorPayee: %v", err)
	}
	u, ok, _ := repo.GetUser(ctx, "p-main-1")
	if !ok || u.Role != PayeeRole || u.IsActive || u.PinHash != "" || u.DisplayName != "Sam Jones" || u.Username != "payee:sam jones" {
		t.Fatalf("mirrored payee wrong: %+v ok=%v", u, ok)
	}
	if id, found, _ := repo.FindPayee(ctx, "sam jones"); !found || id != "p-main-1" {
		t.Fatalf("FindPayee after mirror: %q %v", id, found)
	}
}

func TestMirrorPayee_Idempotent(t *testing.T) {
	ctx := context.Background()
	repo, _ := newAuthTestRepo(t)
	for i := 0; i < 2; i++ {
		if err := repo.MirrorPayee(ctx, "p1", "Sam"); err != nil {
			t.Fatalf("mirror %d: %v", i, err)
		}
	}
	if err := repo.MirrorPayee(ctx, "p1", "Sam J"); err != nil {
		t.Fatal(err)
	}
	u, _, _ := repo.GetUser(ctx, "p1")
	if u.DisplayName != "Sam J" || u.Role != PayeeRole {
		t.Fatalf("rename mirror: %+v", u)
	}
	if err := repo.MirrorPayee(ctx, "p2", "~bad"); !errors.Is(err, ErrPayeeNameInvalid) {
		t.Fatalf("invalid name err = %v", err)
	}
}

func TestMirrorPayee_RefusesToConvertALogin(t *testing.T) {
	ctx := context.Background()
	repo, db := newAuthTestRepo(t)
	if _, err := db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('u1','sam','Sam Login','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	if err := repo.MirrorPayee(ctx, "u1", "Sam"); err == nil {
		t.Fatal("same id as a login must be refused")
	}
	if u, _, _ := repo.GetUser(ctx, "u1"); u.Role != "cashier" || !u.IsActive {
		t.Fatalf("login was changed: %+v", u)
	}
	if _, err := db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('u2','payee:kim','Kim','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	if err := repo.MirrorPayee(ctx, "p9", "Kim"); err == nil {
		t.Fatal("a login holding the payee key must make the mirror fail")
	}
}

func TestEnsurePayeeFromTill_AuditPayloadCarriesTillNotName(t *testing.T) {
	ctx := context.Background()
	repo, db := newAuthTestRepo(t)
	if _, err := db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('act','act','Actor','manager',1)`); err != nil {
		t.Fatal(err)
	}
	id, created, err := repo.EnsurePayeeFromTill(ctx, "Sam Jones", "act", "Till 2", "2026-01-01T00:00:00Z")
	if err != nil || !created {
		t.Fatalf("id=%q created=%v err=%v", id, created, err)
	}
	var actor, payload string
	if err := db.QueryRow(`SELECT actor_id, data_json FROM audit_log WHERE action='tips_payee_created' AND entity_id=?`, id).Scan(&actor, &payload); err != nil {
		t.Fatal(err)
	}
	if actor != "act" || !strings.Contains(payload, `"via":"till-sync"`) || !strings.Contains(payload, `"till":"Till 2"`) || strings.Contains(strings.ToLower(payload), "sam") {
		t.Fatalf("actor=%q payload=%q", actor, payload)
	}
	if _, created, _ := repo.EnsurePayeeFromTill(ctx, "sam jones", "act", "Till 2", "2026-01-01T00:00:01Z"); created {
		t.Fatal("reuse must not report created")
	}
	var n int
	_ = db.QueryRow(`SELECT count(*) FROM audit_log WHERE action='tips_payee_created'`).Scan(&n)
	if n != 1 {
		t.Fatalf("audit rows = %d, want 1", n)
	}
}

// ut-docs#7310 review M1: every payee path refuses control, format (bidi,
// zero-width) characters and invalid UTF-8.
func TestPayeeNames_RefuseControlFormatAndInvalidUTF8(t *testing.T) {
	ctx := context.Background()
	repo, db := newAuthTestRepo(t)
	for _, label := range []string{"Sam\u202e", "Sa\u200bm", "Sam\u2066", "Sam\ufeff", "Sam\x07", "Sam\xff"} {
		if _, _, err := repo.EnsurePayee(ctx, label); !errors.Is(err, ErrPayeeNameInvalid) {
			t.Errorf("EnsurePayee(%q) err = %v", label, err)
		}
		if _, _, err := repo.EnsurePayeeFromTill(ctx, label, "a", "till", "2026-01-01T00:00:00Z"); !errors.Is(err, ErrPayeeNameInvalid) {
			t.Errorf("EnsurePayeeFromTill(%q) err = %v", label, err)
		}
		if err := repo.MirrorPayee(ctx, "p-x", label); !errors.Is(err, ErrPayeeNameInvalid) {
			t.Errorf("MirrorPayee(%q) err = %v", label, err)
		}
	}
	var n int
	_ = db.QueryRow(`SELECT count(*) FROM users WHERE role='payee'`).Scan(&n)
	if n != 0 {
		t.Fatalf("refused names wrote %d rows", n)
	}
}

// ut-docs#7310 review L1: an upsert that touches no row (the existing row is
// not a payee) is an error, not a silent success.
func TestMirrorPayee_ZeroRowsAffectedIsAnError(t *testing.T) {
	ctx := context.Background()
	repo, db := newAuthTestRepo(t)
	if _, err := db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('u1','sam','Sam Login','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	// Bypass the pre-check race: the WHERE users.role='payee' guard matches 0 rows.
	if err := repo.mirrorPayeeUpsert(ctx, "u1", "payee:sam", "Sam"); !errors.Is(err, errPayeeReserved) {
		t.Fatalf("0-row upsert err = %v, want errPayeeReserved", err)
	}
}
