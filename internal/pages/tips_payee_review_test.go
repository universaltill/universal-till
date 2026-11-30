package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
)

// Fable review of ADR-0063 amendment 1 (ut-docs#7247): handler-level tests
// T7, T8, T10, T11, T17, T18, T20 and the template test of condition C5.

func nowDate() string { return time.Now().Format("2006-01-02") }

func TestFableT7_UsersPagePayeeWritesRefused(t *testing.T) {
	mux, dp, _ := newUsersTestDeps(t)
	insertTestUserWithPIN(t, dp.Db, "adm1", "boss", "Boss", "admin", "x")
	if _, err := dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('p1','payee:sam','Sam Payee','payee',0)`); err != nil {
		t.Fatal(err)
	}
	adm := &auth.User{ID: "adm1", Role: "admin"}
	for _, c := range []struct {
		path string
		form url.Values
	}{
		{"/api/users/p1/pin", url.Values{"pin": {"4242"}}},
		{"/api/users/p1/active", url.Values{"active": {"1"}}},
		{"/api/users/p1/role", url.Values{"role": {"cashier"}}},
		{"/api/users/p1/promote-super-admin", url.Values{}},
		{"/api/users", url.Values{"username": {"payee:x"}, "display_name": {"X"}, "role": {"payee"}}},
	} {
		// The users page answers a refusal as an inline error (htmx), so the
		// test asserts the row, not the status.
		if rec := postForm(mux, c.path, c.form, adm); strings.Contains(rec.Body.String(), "saved") {
			t.Errorf("%s: %s", c.path, rec.Body.String())
		}
	}
	var role string
	var active int
	var pin *string
	if err := dp.Db.QueryRow(`SELECT role, is_active, pin_hash FROM users WHERE id='p1'`).Scan(&role, &active, &pin); err != nil {
		t.Fatal(err)
	}
	if role != "payee" || active != 0 || pin != nil {
		t.Fatalf("payee row changed: role=%s active=%d pin=%v", role, active, pin)
	}
	var n int
	_ = dp.Db.QueryRow(`SELECT count(*) FROM users WHERE username LIKE 'payee:%'`).Scan(&n)
	if n != 1 {
		t.Fatalf("payee-prefixed users = %d, want 1", n)
	}
}

func TestFableT7_SyncUsersPayeeWritesRefused(t *testing.T) {
	mux, dp := newSyncUsersTestDeps(t)
	if _, err := dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('p1','payee:sam','Sam Payee','payee',0)`); err != nil {
		t.Fatal(err)
	}
	hash, _ := auth.HashPIN("4242")
	for _, in := range []syncUserApplyRequest{
		{Op: "set_pin", UserID: "p1", PinHash: hash, ActorID: "adm-1"},
		{Op: "set_active", UserID: "p1", Active: boolPtr(true), ActorID: "adm-1"},
		{Op: "set_role", UserID: "p1", Role: "cashier", ActorID: "adm-1"},
		{Op: "create", Username: "x", DisplayName: "X", Role: "payee", ActorID: "adm-1"},
		{Op: "create", Username: "Payee:Sam2", DisplayName: "X", Role: "cashier", ActorID: "adm-1"},
	} {
		rec := postSyncUserApply(mux, applyBody(t, in), syncUsersBearer)
		if rec.Code < 400 {
			t.Errorf("%s: code %d, want a refusal: %s", in.Op, rec.Code, rec.Body.String())
		}
	}
	var role string
	var active int
	var pin *string
	_ = dp.Db.QueryRow(`SELECT role, is_active, pin_hash FROM users WHERE id='p1'`).Scan(&role, &active, &pin)
	if role != "payee" || active != 0 || pin != nil {
		t.Fatalf("payee row changed: role=%s active=%d pin=%v", role, active, pin)
	}
	var n int
	_ = dp.Db.QueryRow(`SELECT count(*) FROM users WHERE lower(username) LIKE 'payee:%'`).Scan(&n)
	if n != 1 {
		t.Fatalf("payee-prefixed users = %d, want 1", n)
	}
}

func TestFableT7_CloudDirectivesPayeeWritesRefused(t *testing.T) {
	e := newUserDirectiveEnv(t)
	ctx := t.Context()
	e.addUser(t, "u-admin", "boss", "admin", "1111", true)
	if _, err := e.dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('p1','payee:sam','Sam Payee','payee',0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.hooks.SaveUser(ctx, cloudsync.UserDirective{DirectiveID: "d1", Type: "save_user", UserID: "p1", Role: sp("cashier")}); err == nil {
		t.Error("save_user naming a payee must fail")
	}
	if _, err := e.hooks.SaveUser(ctx, cloudsync.UserDirective{DirectiveID: "d2", Type: "save_user", UserID: "p1", Active: bp(true)}); err == nil {
		t.Error("save_user activating a payee must fail")
	}
	// R5 (ut-docs#7306): set_user_pin naming a payee is refused too.
	sealed := e.seal(t, "4242", "d5", "set_user_pin", "p1")
	if _, err := e.hooks.SetUserPIN(ctx, cloudsync.UserDirective{DirectiveID: "d5", Type: "set_user_pin", CreatedBy: "owner-1", UserID: "p1", PINSealed: &sealed}); err == nil {
		t.Error("set_user_pin naming a payee must fail")
	}
	_, _ = e.hooks.DeactivateUser(ctx, cloudsync.UserDirective{DirectiveID: "d3", Type: "deactivate_user", UserID: "p1"})
	if _, err := e.hooks.SaveUser(ctx, cloudsync.UserDirective{DirectiveID: "d4", Type: "save_user", UserID: "5b0a8c3e-3333-4333-8333-333333333333", Create: true,
		Username: sp("payee:evil"), DisplayName: sp("Evil"), Role: sp("cashier")}); err == nil {
		t.Error("save_user create with a payee: username must fail")
	}
	u := e.user(t, "p1")
	if u.Role != "payee" || u.IsActive || u.PinHash != "" {
		t.Fatalf("payee row changed: %+v", u)
	}
	var n int
	_ = e.dp.Db.QueryRow(`SELECT count(*) FROM users WHERE username = 'payee:evil'`).Scan(&n)
	if n != 0 {
		t.Fatal("a payee: username was created")
	}
}

// T8: the audit page's actor filter leaves a payee out.
func TestFableT8_AuditActorFilterLeavesPayeesOut(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	_, dp := newReportsPageTestDeps(t)
	if _, err := dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('p1','payee:sam','Zzyzx Payee','payee',0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('w1','w1','Yyvex Worker','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	// newReportsPageTestDeps mounts the reports pages only; mount the audit page.
	amux := http.NewServeMux()
	registerAuditPage(amux, dp)
	rec := getWithUser(amux, "/audit", &auth.User{ID: "mgr1", Role: "admin"})
	if rec.Code != http.StatusOK {
		t.Fatalf("code %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "Zzyzx Payee") {
		t.Fatal("a payee must not be listed in the actor filter")
	}
	if !strings.Contains(rec.Body.String(), "Yyvex Worker") {
		t.Fatal("real users must still be listed")
	}
}

// T10 (handler): an audit failure answers 500 and leaves no payee.
func TestFableT10_PayeeAuditFailureIs500AndNoRow(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	rec := postPayee(mux, "Ghost Actor", &auth.User{ID: "no-such-user", Role: "manager"})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code %d, want 500: %s", rec.Code, rec.Body.String())
	}
	var n int
	_ = dp.Db.QueryRow(`SELECT count(*) FROM users WHERE role='payee'`).Scan(&n)
	if n != 0 {
		t.Fatalf("payee rows = %d, want 0", n)
	}
}

// T11: a cross-origin POST is refused before anything is written.
func TestFableT11_PayeeCreateIsSameOriginOnly(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	for _, h := range []map[string]string{
		{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"},
		{"Origin": "https://evil.example"},
		{"Sec-Fetch-Site": "same-site"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/reports/tips-payees", strings.NewReader(url.Values{"label": {"Evil"}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for k, v := range h {
			req.Header.Set(k, v)
		}
		req = auth.WithUser(req, auth.User{ID: "mgr1", Role: "manager"})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%v: code %d, want 403", h, rec.Code)
		}
	}
	var n int
	_ = dp.Db.QueryRow(`SELECT count(*) FROM users WHERE role='payee'`).Scan(&n)
	if n != 0 {
		t.Fatalf("payee rows = %d, want 0", n)
	}
	// Same-origin still works.
	if rec := postPayee(mux, "Fine", &auth.User{ID: "mgr1", Role: "manager"}); rec.Code != http.StatusOK {
		t.Fatalf("same-origin: %d", rec.Code)
	}
}

// T17 (handler): a name equal to a till user's display name is a 409.
func TestFableT17_PayeeNameHeldByUserIs409(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	if _, err := dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('w1','w1','Ann Lee','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	rec := postPayee(mux, "ann  lee", &auth.User{ID: "mgr1", Role: "manager"})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "till user") {
		t.Fatalf("code %d body %q, want 409 with the translated sentence", rec.Code, rec.Body.String())
	}
	var n int
	_ = dp.Db.QueryRow(`SELECT count(*) FROM users WHERE role='payee'`).Scan(&n)
	if n != 0 {
		t.Fatalf("payee rows = %d", n)
	}
}

// T18: a reuse says created:false, and the page carries the reuse sentence.
func TestFableT18_PayeeReuseIsReportedAndRendered(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, _ := newReportsPageTestDeps(t)
	mgr := &auth.User{ID: "mgr1", Role: "manager"}
	if rec := postPayee(mux, "Sam Jones", mgr); !strings.Contains(rec.Body.String(), `"created":true`) {
		t.Fatalf("first: %s", rec.Body.String())
	}
	if rec := postPayee(mux, "sam jones", mgr); !strings.Contains(rec.Body.String(), `"created":false`) {
		t.Fatalf("reuse must say created:false: %s", rec.Body.String())
	}
	// The suggestion partial carries the core wording for the dialog and the reuse note.
	b, err := readTipsSuggestPartial()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`data-reused="{{ T "reports.tips.payee_reused" }}"`, "data-tips-payee-note", "j.data.created === false"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("template lacks %q", want)
		}
	}
}

// C5 template test: the confirm opener carries the core question, never the
// plugin's label as the whole question.
func TestFableC5_PayeeConfirmQuestionIsCoreWorded(t *testing.T) {
	b, err := readTipsSuggestPartial()
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.Contains(s, `data-confirm-q="{{ T "reports.tips.payee_confirm" }}"`) {
		t.Error("the opener must carry the core question key")
	}
	if strings.Contains(s, "UT.confirm(label,") {
		t.Error("the plugin label must not be the whole question")
	}
	if !strings.Contains(s, "UT.confirm(pb.getAttribute('data-confirm-q').replace('%s', function () { return label; })") {
		t.Error("the question must be the core sentence with the name inserted")
	}
}

// T20: a payee id is accepted as a payout target, listed in the tab's worker
// list, and its name is in the CSV.
func TestFableT20_PayeeIsPayoutTargetListedAndExported(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	pid, _, err := data.NewAuthRepo(dp.Db).EnsurePayee(t.Context(), "Sam Jones")
	if err != nil {
		t.Fatal(err)
	}
	mgr := &auth.User{ID: "mgr1", Role: "manager"}
	today := nowDate()
	rec := postForm(mux, "/api/reports/worker-allocations", url.Values{"date": {today}, "cashier_id": {pid}, "source_type": {"tip"}, "amount": {"500"}}, mgr)
	if rec.Code != http.StatusOK {
		t.Fatalf("payout to a payee: %d %s", rec.Code, rec.Body.String())
	}
	if n := workerAllocationCount(t, dp); n != 1 {
		t.Fatalf("allocations = %d, want 1", n)
	}
	tab := getWithUser(mux, "/ui/reports/tab/tips", mgr)
	if !strings.Contains(tab.Body.String(), `value="`+pid+`"`) || !strings.Contains(tab.Body.String(), "Sam Jones") {
		t.Fatalf("the tips tab worker list must contain the payee: %s", tab.Body.String())
	}
	csv := getWithUser(mux, "/api/reports/worker-allocations/export?from="+today+"&to="+today, mgr)
	if !strings.Contains(csv.Body.String(), "Sam Jones") {
		t.Fatalf("the CSV must carry the payee's name: %s", csv.Body.String())
	}
}

func readTipsSuggestPartial() ([]byte, error) {
	if b, err := os.ReadFile("web/ui/partials/reports_tips_suggest.html"); err == nil {
		return b, nil
	}
	return os.ReadFile("../../web/ui/partials/reports_tips_suggest.html")
}
