package pages

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7416 / ADR-0115 §1 amendment (2026-12-04): with
// users.apply_elevation_required on, the main till verifies the acting
// operator's PIN (actor_pin) on /api/sync/users/apply, over pinned TLS only,
// behind a per-till failure limiter. The PINs below are test data.
const (
	proofAdminPIN  = "7391" // adm-1, seeded by newSyncUsersTestDeps
	proofSuperPIN  = "583920"
	proofTargetPIN = "4455"
)

func setProofFlag(t *testing.T, dp *common.Deps, v string) {
	t.Helper()
	if err := dp.Settings.Set(t.Context(), common.KeyUserApplyProofRequired, v); err != nil {
		t.Fatal(err)
	}
}

func postSyncUserApplyTLS(mux *http.ServeMux, body, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/sync/users/apply", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.TLS = &tls.ConnectionState{}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// proofClock is a settable fake clock.
type proofClock struct{ t time.Time }

func (c *proofClock) now() time.Time          { return c.t }
func (c *proofClock) advance(d time.Duration) { c.t = c.t.Add(d) }

// useProofLimiter swaps the package limiter for a fake-clock one.
func useProofLimiter(t *testing.T) (*proofLimiter, *proofClock) {
	t.Helper()
	clk := &proofClock{t: time.Now()}
	lim := newProofLimiter(clk.now)
	prev := userApplyProofLimiter
	userApplyProofLimiter = lim
	t.Cleanup(func() { userApplyProofLimiter = prev })
	return lim, clk
}

// proofFixture seeds a main till with the flag ON: adm-1 (PIN 7391, admin),
// sa-1 (super_admin, PIN 583920), c-1 (cashier target, PIN 4455).
func proofFixture(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	mux, dp := newSyncUsersTestDeps(t)
	sa, _ := auth.HashPIN(proofSuperPIN)
	insertTestUserWithPIN(t, dp.Db, "sa-1", "sa1", "Super One", "super_admin", sa)
	c, _ := auth.HashPIN(proofTargetPIN)
	insertTestUserWithPIN(t, dp.Db, "c-1", "cara", "Cara", "cashier", c)
	setProofFlag(t, dp, "true")
	useProofLimiter(t)
	return mux, dp
}

type proofCase struct {
	name  string
	actor string
	pin   string // the actor's real PIN
	req   syncUserApplyRequest
	// changed reports whether the op's write is visible.
	changed func(t *testing.T, dp *common.Deps) bool
}

func proofCases() []proofCase {
	return []proofCase{
		{"create", "adm-1", proofAdminPIN,
			syncUserApplyRequest{Op: "create", Username: "rana", DisplayName: "Rana", Role: "cashier"},
			func(t *testing.T, dp *common.Deps) bool {
				taken, _ := data.NewAuthRepo(dp.Db).UsernameTaken(t.Context(), "rana")
				return taken
			}},
		{"set_pin", "adm-1", proofAdminPIN,
			syncUserApplyRequest{Op: "set_pin", UserID: "c-1", PinHash: mustHashPIN("9911")},
			func(t *testing.T, dp *common.Deps) bool {
				return auth.VerifyPIN("9911", mustGetUser(t, dp, "c-1").PinHash)
			}},
		{"set_active", "adm-1", proofAdminPIN,
			syncUserApplyRequest{Op: "set_active", UserID: "c-1", Active: boolPtr(false)},
			func(t *testing.T, dp *common.Deps) bool { return !mustGetUser(t, dp, "c-1").IsActive }},
		{"set_role", "adm-1", proofAdminPIN,
			syncUserApplyRequest{Op: "set_role", UserID: "c-1", Role: "manager"},
			func(t *testing.T, dp *common.Deps) bool { return mustGetUser(t, dp, "c-1").Role == "manager" }},
		{"set_role_super_admin", "sa-1", proofSuperPIN,
			syncUserApplyRequest{Op: "set_role", UserID: "c-1", Role: "super_admin"},
			func(t *testing.T, dp *common.Deps) bool { return mustGetUser(t, dp, "c-1").Role == "super_admin" }},
	}
}

func mustHashPIN(p string) string {
	h, err := auth.HashPIN(p)
	if err != nil {
		panic(err)
	}
	return h
}

func (pc proofCase) body(t *testing.T, actorPIN string) string {
	in := pc.req
	in.ActorID = pc.actor
	in.ActorPIN = actorPIN
	return applyBody(t, in)
}

func proofAuditCount(t *testing.T, dp *common.Deps, action string) int {
	t.Helper()
	var n int
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = ?`, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// AC1: flag unset or false -> actor_pin is never looked at.
func TestSyncUsersProof_FlagOff_IgnoresActorPIN_7416(t *testing.T) {
	for _, flag := range []string{"", "false"} {
		for _, pc := range proofCases() {
			t.Run(pc.name+"/flag="+flag, func(t *testing.T) {
				mux, dp := newSyncUsersTestDeps(t)
				sa, _ := auth.HashPIN(proofSuperPIN)
				insertTestUserWithPIN(t, dp.Db, "sa-1", "sa1", "Super One", "super_admin", sa)
				c, _ := auth.HashPIN(proofTargetPIN)
				insertTestUserWithPIN(t, dp.Db, "c-1", "cara", "Cara", "cashier", c)
				if flag != "" {
					setProofFlag(t, dp, flag)
				}
				lim, _ := useProofLimiter(t)
				rec := postSyncUserApply(mux, pc.body(t, "000000"), syncUsersBearer) // wrong PIN, plain HTTP
				if rec.Code != http.StatusOK {
					t.Fatalf("flag off: status %d body %q, want today's 200", rec.Code, rec.Body.String())
				}
				if !pc.changed(t, dp) {
					t.Fatal("flag off: the change was not applied")
				}
				if len(lim.m) != 0 {
					t.Fatal("flag off must never touch the limiter")
				}
			})
		}
	}
}

// AC2: flag on, no actor_pin -> refused per op, nothing written.
func TestSyncUsersProof_FlagOn_NoPINRefusedPerOp_7416(t *testing.T) {
	for _, pc := range proofCases() {
		t.Run(pc.name, func(t *testing.T) {
			mux, dp := proofFixture(t)
			wantSyncUserError(t, postSyncUserApplyTLS(mux, pc.body(t, ""), syncUsersBearer), http.StatusForbidden, "operator_proof_required")
			if pc.changed(t, dp) {
				t.Fatal("a refused call wrote the change")
			}
			for _, a := range []string{"user_create", "user_pin_set", "user_deactivate", "user_role_changed", "user_apply_proof_refused"} {
				if n := proofAuditCount(t, dp, a); n != 0 {
					t.Fatalf("audit %s = %d after a required-refusal, want 0", a, n)
				}
			}
		})
	}
}

// AC3: flag on, TLS + the actor's own PIN -> applied, attributed to the actor.
func TestSyncUsersProof_FlagOn_ValidPINApplies_7416(t *testing.T) {
	for _, pc := range proofCases() {
		t.Run(pc.name, func(t *testing.T) {
			mux, dp := proofFixture(t)
			rec := postSyncUserApplyTLS(mux, pc.body(t, pc.pin), syncUsersBearer)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d body %q, want 200", rec.Code, rec.Body.String())
			}
			if !pc.changed(t, dp) {
				t.Fatal("proven change was not applied")
			}
			var n int
			if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE actor_id = ? AND entity_type = 'user' AND action LIKE 'user\_%' ESCAPE '\'`, pc.actor).Scan(&n); err != nil || n == 0 {
				t.Fatalf("no audit row attributed to %s (n=%d err=%v)", pc.actor, n, err)
			}
		})
	}
}

// AC4: forged proofs.
func TestSyncUsersProof_FlagOn_ForgedProofsRefused_7416(t *testing.T) {
	for _, pc := range proofCases() {
		forged := []struct{ name, pin string }{
			{"wrong pin", "000000"},
			{"another users correct pin", proofTargetPIN},
			{"malformed", "12ab"},
			{"inactive actor", "inactive-actor"},
			{"actor without pin", "no-pin-actor"},
		}
		for _, f := range forged {
			t.Run(pc.name+"/"+f.name, func(t *testing.T) {
				mux, dp := proofFixture(t)
				in := pc.req
				in.ActorID, in.ActorPIN = pc.actor, f.pin
				switch f.name {
				case "inactive actor":
					// the actor is deactivated on the main till; its own PIN is correct
					if _, err := dp.Db.Exec(`UPDATE users SET is_active = 0 WHERE id = ?`, pc.actor); err != nil {
						t.Fatal(err)
					}
					in.ActorPIN = pc.pin
				case "actor without pin":
					if _, err := dp.Db.Exec(`UPDATE users SET pin_hash = '' WHERE id = ?`, pc.actor); err != nil {
						t.Fatal(err)
					}
					in.ActorPIN = pc.pin
				}
				wantSyncUserError(t, postSyncUserApplyTLS(mux, applyBody(t, in), syncUsersBearer), http.StatusForbidden, "operator_proof_invalid")
				if pc.changed(t, dp) {
					t.Fatal("a forged proof wrote the change")
				}
				if n := proofAuditCount(t, dp, "user_apply_proof_refused"); n != 1 {
					t.Fatalf("user_apply_proof_refused rows = %d, want 1", n)
				}
				var blob string
				if err := dp.Db.QueryRow(`SELECT COALESCE(data_json,'') FROM audit_log WHERE action = 'user_apply_proof_refused'`).Scan(&blob); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(blob, f.pin) || strings.Contains(blob, pc.pin) || strings.Contains(blob, "actor_pin") {
					t.Fatalf("audit payload leaks the proof: %s", blob)
				}
			})
		}
	}
}

// AC4/replay + AC8: a PIN over plain HTTP is never looked at and never counts.
func TestSyncUsersProof_FlagOn_PlainHTTPRefusedBeforePIN_7416(t *testing.T) {
	mux, dp := proofFixture(t)
	lim := userApplyProofLimiter
	for _, pin := range []string{proofAdminPIN, "000000"} {
		in := syncUserApplyRequest{Op: "set_active", UserID: "c-1", Active: boolPtr(false), ActorID: "adm-1", ActorPIN: pin}
		wantSyncUserError(t, postSyncUserApply(mux, applyBody(t, in), syncUsersBearer), http.StatusForbidden, "tls_required")
	}
	if len(lim.m) != 0 {
		t.Fatalf("limiter has %d bucket(s) after plain-HTTP refusals, want 0", len(lim.m))
	}
	if !mustGetUser(t, dp, "c-1").IsActive {
		t.Fatal("plain-HTTP call changed the user")
	}
	if n := proofAuditCount(t, dp, "user_apply_proof_refused"); n != 0 {
		t.Fatalf("plain-HTTP refusals audited %d guesses, want 0", n)
	}
}

// AC5 (unit): per-till limiter.
func TestProofLimiter_LocksPerTillNotDevice_7416(t *testing.T) {
	clk := &proofClock{t: time.Now()}
	l := newProofLimiter(clk.now)
	fail := func(till string) (lockedNow bool) {
		ok, _ := l.begin(till)
		if !ok {
			t.Fatalf("begin refused on %s unexpectedly", till)
		}
		return l.end(till, false)
	}
	for i := 0; i < proofMaxFailures-1; i++ {
		if fail("A") {
			t.Fatalf("locked after %d failures", i+1)
		}
	}
	if !fail("A") {
		t.Fatal("fifth failure did not lock")
	}
	if ok, ra := l.begin("A"); ok || ra != proofLockBase {
		t.Fatalf("begin after lock = %v retry %v; want refused for exactly %v", ok, ra, proofLockBase)
	}
	if ok, _ := l.begin("B"); !ok {
		t.Fatal("till B was locked by till A's failures")
	}
	l.end("B", true)

	// Escalation: 30s, 60s, 2, 4, 8 min, then the 15 min cap, exactly.
	clk.advance(proofLockBase)
	for round, want := range []time.Duration{
		time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute,
		proofLockMax, proofLockMax, proofLockMax,
	} {
		for i := 0; i < proofMaxFailures; i++ {
			if ok, _ := l.begin("A"); !ok {
				t.Fatalf("round %d: begin refused before the window filled", round+1)
			}
			l.end("A", false)
		}
		ok, ra := l.begin("A")
		if ok || ra != want {
			t.Fatalf("round %d: begin ok=%v retry %v, want refused for exactly %v", round+1, ok, ra, want)
		}
		clk.advance(ra)
		if ok, _ := l.begin("A"); !ok {
			t.Fatalf("round %d: still locked once the lock elapsed", round+1)
		}
		l.end("A", true)
	}
}

func TestProofLimiter_SuccessDoesNotClearWindowAndQuietResets_7416(t *testing.T) {
	clk := &proofClock{t: time.Now()}
	l := newProofLimiter(clk.now)
	for i := 0; i < proofMaxFailures-1; i++ {
		l.begin("A")
		l.end("A", false)
	}
	l.begin("A")
	l.end("A", true) // a success must not wipe the 4 failures
	l.begin("A")
	if !l.end("A", false) {
		t.Fatal("a success cleared the failure window (ut-docs#7601 lesson)")
	}
	// Quiet hour: lock history decays.
	clk.advance(proofQuietReset + time.Minute)
	if ok, _ := l.begin("A"); !ok {
		t.Fatal("still locked after a quiet hour")
	}
	l.end("A", true)
	for i := 0; i < proofMaxFailures; i++ {
		l.begin("A")
		l.end("A", false)
	}
	if _, ra := l.begin("A"); ra > proofLockBase {
		t.Fatalf("lock after a quiet hour = %v, want the base %v again", ra, proofLockBase)
	}
}

func TestProofLimiter_InflightCountsAgainstTheCap_7416(t *testing.T) {
	clk := &proofClock{t: time.Now()}
	l := newProofLimiter(clk.now)
	for i := 0; i < proofMaxFailures; i++ {
		if ok, _ := l.begin("A"); !ok {
			t.Fatalf("begin %d refused", i)
		}
	}
	if ok, _ := l.begin("A"); ok {
		t.Fatal("a concurrent burst past the cap was admitted")
	}
}

func TestSyncUsersProof_LockoutLeavesLoginAlone_7416(t *testing.T) {
	mux, dp := proofFixture(t)
	// A login service on the handler's Deps: a proof lockout must not feed
	// its failure counter. This catches a proof routed through d.AuthSvc;
	// the handler reads no auth.Service today (review round 2, N1).
	dp.AuthSvc = auth.NewService(dp.Db)
	for i := 0; i < proofMaxFailures; i++ {
		in := syncUserApplyRequest{Op: "set_active", UserID: "c-1", Active: boolPtr(false), ActorID: "adm-1", ActorPIN: "000000"}
		wantSyncUserError(t, postSyncUserApplyTLS(mux, applyBody(t, in), syncUsersBearer), http.StatusForbidden, "operator_proof_invalid")
	}
	good := syncUserApplyRequest{Op: "set_active", UserID: "c-1", Active: boolPtr(false), ActorID: "adm-1", ActorPIN: proofAdminPIN}
	rec := postSyncUserApplyTLS(mux, applyBody(t, good), syncUsersBearer)
	wantSyncUserError(t, rec, http.StatusTooManyRequests, "operator_proof_locked")
	if ra, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || ra < 1 {
		t.Fatalf("Retry-After = %q, want whole seconds >= 1", rec.Header().Get("Retry-After"))
	}
	if !mustGetUser(t, dp, "c-1").IsActive {
		t.Fatal("a locked till's call changed the user")
	}
	if n := proofAuditCount(t, dp, "user_apply_proof_locked_out"); n != 1 {
		t.Fatalf("lockout audit rows = %d, want 1", n)
	}
	// The device-wide login lockout is untouched: the shared service logs in.
	if _, _, err := dp.AuthSvc.Login(t.Context(), proofAdminPIN); err != nil {
		t.Fatalf("login after a proof lockout: %v", err)
	}
}

// AC6: a self set_pin needs the actor's own current PIN.
func TestSyncUsersProof_SelfPINNeedsOwnPIN_7416(t *testing.T) {
	newHash := mustHashPIN("9911")
	self := func(pin string) string {
		return applyBody(t, syncUserApplyRequest{Op: "set_pin", UserID: "c-1", PinHash: newHash, ActorID: "c-1", ActorPIN: pin})
	}
	// c-1 must be allowed to change its own PIN: authorizeUserChange permits it.
	for _, pin := range []string{"", "000000"} {
		mux, dp := proofFixture(t)
		rec := postSyncUserApplyTLS(mux, self(pin), syncUsersBearer)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("pin %q: status %d body %q, want 403", pin, rec.Code, rec.Body.String())
		}
		if auth.VerifyPIN("9911", mustGetUser(t, dp, "c-1").PinHash) {
			t.Fatal("refused self set_pin wrote")
		}
	}
	mux, dp := proofFixture(t)
	if rec := postSyncUserApplyTLS(mux, self(proofTargetPIN), syncUsersBearer); rec.Code != http.StatusOK {
		t.Fatalf("own PIN: status %d body %q, want 200", rec.Code, rec.Body.String())
	}
	if !auth.VerifyPIN("9911", mustGetUser(t, dp, "c-1").PinHash) {
		t.Fatal("proven self set_pin not applied")
	}
}

// AC7: system and kiosk can never prove.
func TestSyncUsersProof_SystemAndKioskNeverProve_7416(t *testing.T) {
	mux, dp := proofFixture(t)
	h := mustHashPIN("6677")
	if _, err := dp.Db.Exec(`UPDATE users SET pin_hash = ? WHERE id IN ('kiosk','system')`, h); err != nil {
		t.Fatal(err)
	}
	for _, actor := range []string{"kiosk", "system"} {
		in := syncUserApplyRequest{Op: "set_active", UserID: "c-1", Active: boolPtr(false), ActorID: actor, ActorPIN: "6677"}
		wantSyncUserError(t, postSyncUserApplyTLS(mux, applyBody(t, in), syncUsersBearer), http.StatusForbidden, "operator_proof_invalid")
	}
	if !mustGetUser(t, dp, "c-1").IsActive {
		t.Fatal("system/kiosk proof changed a user")
	}
}

// AC12: ensure_payee is never gated.
func TestSyncUsersProof_EnsurePayeeUnaffected_7416(t *testing.T) {
	mux, _ := proofFixture(t)
	body := applyBody(t, syncUserApplyRequest{Op: "ensure_payee", DisplayName: "Pat Payee", ActorID: "adm-1"})
	if rec := postSyncUserApply(mux, body, syncUsersBearer); rec.Code != http.StatusOK {
		t.Fatalf("ensure_payee with the flag on: status %d body %q, want 200", rec.Code, rec.Body.String())
	}
}

func TestSyncUsersProof_FlagValues_7416(t *testing.T) {
	_, dp := newSyncUsersTestDeps(t)
	if dp.UserApplyProofRequired(t.Context()) {
		t.Fatal("unset must be off")
	}
	for _, tc := range []struct {
		v    string
		want bool
	}{{"false", false}, {"0", false}, {"nope", false}, {"true", true}, {" TRUE ", true}, {"1", true}, {"on", true}, {"off", false}} {
		setProofFlag(t, dp, tc.v)
		if got := dp.UserApplyProofRequired(t.Context()); got != tc.want {
			t.Errorf("UserApplyProofRequired(%q) = %v, want %v", tc.v, got, tc.want)
		}
	}
}

// AC10: no PIN or actor_pin in logs or audit rows across the flows.
func TestSyncUsersProof_NeverLogsPIN_7416(t *testing.T) {
	var buf lockedBuffer
	t.Cleanup(logging.CaptureForTest(&buf))
	mux, dp := proofFixture(t)
	const wrong = "194562"
	for _, pc := range proofCases() {
		_ = postSyncUserApplyTLS(mux, pc.body(t, wrong), syncUsersBearer)
	}
	// Valid ones too (the limiter has room: fresh state per case below).
	userApplyProofLimiter = newProofLimiter(time.Now)
	sa := proofCases()[4]
	_ = postSyncUserApplyTLS(mux, sa.body(t, sa.pin), syncUsersBearer)

	out := buf.String()
	if !strings.Contains(out, "refused (operator_proof_invalid)") {
		t.Fatalf("log capture did not see the refusal line:\n%s", out)
	}
	for _, secret := range []string{wrong, proofAdminPIN, proofSuperPIN, "actor_pin"} {
		if strings.Contains(out, secret) {
			t.Fatalf("log output leaks %q:\n%s", secret, out)
		}
	}
	rows, err := dp.Db.Query(`SELECT COALESCE(actor_id,''),entity_type,entity_id,action,COALESCE(data_json,'') FROM audit_log`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var a, b, c, d, e string
		if err := rows.Scan(&a, &b, &c, &d, &e); err != nil {
			t.Fatal(err)
		}
		row := a + "|" + b + "|" + c + "|" + d + "|" + e
		for _, secret := range []string{wrong, proofAdminPIN, proofSuperPIN, "actor_pin"} {
			if strings.Contains(row, secret) {
				t.Fatalf("audit row leaks %q: %s", secret, row)
			}
		}
	}
}
