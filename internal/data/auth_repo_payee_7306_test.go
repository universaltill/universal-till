package data

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// ut-docs#7306 (Fable F3, tests T13-T15; re-check R4): Remove payee, Correct
// name, and the rule for a retired payee row.

const t7306Now = "2026-11-28T10:00:00Z" // fixed-date:ok only an audit timestamp, never compared with the clock

func auditRowsFor(t *testing.T, ar *AuthRepo, id string) (n int, payloads string) {
	t.Helper()
	rows, err := ar.db.Query(`SELECT action || '|' || COALESCE(data_json,'') FROM audit_log WHERE entity_id = ?`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		n++
		payloads += s + ";"
	}
	return n, payloads
}

func seedActor(t *testing.T, ar *AuthRepo) string {
	t.Helper()
	id, err := ar.CreateUser(context.Background(), "boss", "Boss", "admin")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// T13: an unreferenced payee is deleted; the audit row has no name.
func TestT13_RemovePayeeUnreferencedDeletesRowAuditHasNoName(t *testing.T) {
	ctx := context.Background()
	ar, _ := newAuthTestRepo(t)
	actor := seedActor(t, ar)
	id, _, _ := ar.EnsurePayee(ctx, "Mistaken Mo")
	deleted, err := ar.RemovePayee(ctx, id, "Former worker", actor, t7306Now)
	if err != nil || !deleted {
		t.Fatalf("deleted=%v err=%v, want deleted", deleted, err)
	}
	if _, ok, _ := ar.GetUser(ctx, id); ok {
		t.Fatal("the row must be gone")
	}
	n, p := auditRowsFor(t, ar, id)
	if n != 1 {
		t.Fatalf("audit rows=%d %q, want one without the name", n, p)
	}
	if strings.Contains(strings.ToLower(p), "mistaken") {
		t.Fatalf("audit leaks the former name: %q", p)
	}
	if want := "tips_payee_deleted|{}"; !strings.Contains(p, want) {
		t.Fatalf("remove audit payload = %q, want %q (empty payload: no former name)", p, want)
	}
}

// T14: a referenced payee keeps its id, loses its name, frees its key; the
// allocations are still listed; the same label afterwards makes a new id.
func TestT14_RemovePayeeReferencedAnonymisesInPlace(t *testing.T) {
	ctx := context.Background()
	ar, d := newAuthTestRepo(t)
	actor := seedActor(t, ar)
	id, _, _ := ar.EnsurePayee(ctx, "Sam Jones")
	mustExec(t, d, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES('wa1','tip','',?,500,'2026-01-05T10:00:00Z','')`, id)
	deleted, err := ar.RemovePayee(ctx, id, "Former worker "+id[:6], actor, t7306Now)
	if err != nil || deleted {
		t.Fatalf("deleted=%v err=%v, want anonymised", deleted, err)
	}
	u, ok, _ := ar.GetUser(ctx, id)
	if !ok || u.DisplayName != "Former worker "+id[:6] || strings.Contains(u.Username, "sam") {
		t.Fatalf("row not anonymised: %+v ok=%v", u, ok)
	}
	var n int
	_ = d.QueryRow(`SELECT count(*) FROM worker_allocations WHERE cashier_id = ?`, id).Scan(&n)
	if n != 1 {
		t.Fatalf("allocations naming the id = %d, want 1", n)
	}
	if _, p := auditRowsFor(t, ar, id); strings.Contains(p, "Sam") {
		t.Fatalf("audit leaks the name: %q", p)
	}
	id2, created, err := ar.EnsurePayee(ctx, "Sam Jones")
	if err != nil || !created || id2 == id {
		t.Fatalf("same label afterwards: id2=%s created=%v err=%v, want a new payee", id2, created, err)
	}
	if _, err := ar.RemovePayee(ctx, id, "x", actor, t7306Now); !errors.Is(err, ErrPayeeRetired) {
		t.Fatalf("removing a removed payee: %v, want ErrPayeeRetired", err)
	}
}

// T15: Correct name changes display name and key together; a taken key is
// refused with no change; the audit row has ids only.
func TestT15_CorrectPayeeNameOneTxTakenRefusedAuditIdsOnly(t *testing.T) {
	ctx := context.Background()
	ar, _ := newAuthTestRepo(t)
	actor := seedActor(t, ar)
	id, _, _ := ar.EnsurePayee(ctx, "Sam Jonse")
	other, _, _ := ar.EnsurePayee(ctx, "Other Person")
	got, err := ar.CorrectPayeeName(ctx, id, "  Sam   Jones ", actor, t7306Now)
	if err != nil || got != "Sam Jones" {
		t.Fatalf("got %q err %v", got, err)
	}
	if fid, found, _ := ar.FindPayee(ctx, "sam jones"); !found || fid != id {
		t.Fatalf("new key must find the same id: %s %v", fid, found)
	}
	if _, found, _ := ar.FindPayee(ctx, "Sam Jonse"); found {
		t.Fatal("the old key must be free")
	}
	if _, err := ar.CorrectPayeeName(ctx, id, "other person", actor, t7306Now); !errors.Is(err, ErrPayeeNameTaken) {
		t.Fatalf("taken key: %v, want ErrPayeeNameTaken", err)
	}
	if u, _, _ := ar.GetUser(ctx, id); u.DisplayName != "Sam Jones" {
		t.Fatalf("a refused correction changed the row: %+v", u)
	}
	_, _ = ar.CreateUser(ctx, "ann", "Ann Lee", "cashier")
	if _, err := ar.CorrectPayeeName(ctx, id, "ann lee", actor, t7306Now); !errors.Is(err, ErrPayeeNameHeldByUser) {
		t.Fatalf("user's name: %v", err)
	}
	if _, err := ar.CorrectPayeeName(ctx, id, strings.Repeat("x", 81), actor, t7306Now); !errors.Is(err, ErrPayeeNameInvalid) {
		t.Fatalf("over-long: %v", err)
	}
	if _, err := ar.CorrectPayeeName(ctx, "no-such", "Zed", actor, t7306Now); !errors.Is(err, ErrPayeeNotFound) {
		t.Fatalf("missing: %v", err)
	}
	_ = other
	n, p := auditRowsFor(t, ar, id)
	if n != 1 || strings.Contains(p, "Sam") {
		t.Fatalf("audit rows=%d %q, want one, no names", n, p)
	}
	// A failing audit (unknown actor) rolls the correction back.
	if _, err := ar.CorrectPayeeName(ctx, id, "Sam Jonas", "no-such-actor", t7306Now); err == nil {
		t.Fatal("an audit failure must fail the correction")
	}
	if u, _, _ := ar.GetUser(ctx, id); u.DisplayName != "Sam Jones" {
		t.Fatalf("correction survived a failed audit: %+v", u)
	}
}

// R4: after a join the kept local row is retired: not a payout target, still
// listed for history; the main till's row of the same name is the target.
func TestR4_JoinKeptPayeeRowIsNotAPayoutTarget(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")
	mustExec(t, primary, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('main-sam','payee:sam jones','Sam Jones','payee',0)`)
	mustExec(t, replica, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('local-sam','payee:sam jones','Sam Jones','payee',0)`)
	mustExec(t, replica, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES('wa1','tip','','local-sam',500,'2026-01-05T10:00:00Z','')`)
	bundle, _ := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatal(err)
	}
	ar := NewAuthRepo(replica.DB)
	all, _ := ar.ListUsers(ctx)
	var named int
	for _, u := range all {
		if u.DisplayName == "Sam Jones" {
			named++
		}
	}
	if named != 2 {
		t.Fatalf("precondition: two rows named Sam Jones after the join, got %d", named)
	}
	var targets []string
	for _, u := range PayoutWorkers(all) {
		if u.DisplayName == "Sam Jones" {
			targets = append(targets, u.ID)
		}
	}
	if len(targets) != 1 || targets[0] != "main-sam" {
		t.Fatalf("payout targets named Sam Jones = %v, want only main-sam", targets)
	}
	if u, _, _ := ar.GetUser(ctx, "local-sam"); !IsRetiredPayee(u) || u.DisplayName != "Sam Jones" {
		t.Fatalf("the kept local row must read as retired and keep its name: %+v", u)
	}
	// A fresh payee is not retired, so it stays a target.
	if u, _, _ := ar.GetUser(ctx, "main-sam"); IsRetiredPayee(u) {
		t.Fatal("the main till's row must not be retired")
	}
}
