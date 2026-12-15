package pages

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/pages/common"
)

func postPayee(mux *http.ServeMux, label string, user *auth.User) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/reports/tips-payees", strings.NewReader(url.Values{"label": {label}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if user != nil {
		req = auth.WithUser(req, *user)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// ut-docs#7247: core (never a plugin) creates a payee-only user on the
// manager's confirmation; it is inert and audited.
func TestTipsPayee_CreatedByManagerOnly_Inert_7247(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)

	if rec := postPayee(mux, "Sam", &auth.User{ID: "u1", Role: "cashier"}); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier: %d, want 403", rec.Code)
	}
	if rec := postPayee(mux, "  ", &auth.User{ID: "mgr1", Role: "manager"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty label: %d, want 400", rec.Code)
	}
	rec := postPayee(mux, "Sam Jones", &auth.User{ID: "mgr1", Role: "manager"})
	if rec.Code != http.StatusOK {
		t.Fatalf("code %d: %s", rec.Code, rec.Body.String())
	}
	var role string
	var active int
	var pin *string
	var id string
	if err := dp.Db.QueryRow(`SELECT id, role, is_active, pin_hash FROM users WHERE display_name='Sam Jones'`).Scan(&id, &role, &active, &pin); err != nil {
		t.Fatal(err)
	}
	if role != "payee" || active != 0 || pin != nil {
		t.Fatalf("payee must be inactive, PIN-less: role=%s active=%d pin=%v", role, active, pin)
	}
	if !strings.Contains(rec.Body.String(), id) {
		t.Fatalf("response must carry the new id: %s", rec.Body.String())
	}
	// Idempotent per label; one audit row for the creation.
	if rec2 := postPayee(mux, "sam  jones", &auth.User{ID: "mgr1", Role: "manager"}); rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), id) {
		t.Fatalf("repeat: %d %s", rec2.Code, rec2.Body.String())
	}
	var n int
	_ = dp.Db.QueryRow(`SELECT count(*) FROM users WHERE role='payee'`).Scan(&n)
	if n != 1 {
		t.Fatalf("payee rows = %d, want 1", n)
	}
	_ = dp.Db.QueryRow(`SELECT count(*) FROM audit_log WHERE action='tips_payee_created' AND entity_id=?`, id).Scan(&n)
	if n != 1 {
		t.Fatalf("audit rows = %d, want 1", n)
	}
	// The created payee is a valid payout target and a suggestion target.
	if workerAllocationCount(t, dp) != 0 {
		t.Fatal("creating a payee must write no allocation")
	}
}

// A payee never shows on the users admin page (no edit/PIN/activate path in
// the UI) and is never reported to the cloud as a user.
func TestTipsPayee_HiddenFromUsersPageAndCloudReport_7247(t *testing.T) {
	mux, dp, _ := newUsersTestDeps(t)
	insertTestUser(t, dp.Db, "adm1", "boss", "Boss Person", "admin")
	if _, err := dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('p1','payee:sam','Sam Payee','payee',0)`); err != nil {
		t.Fatal(err)
	}
	rec := getWithUser(mux, "/users", &auth.User{ID: "adm1", Role: "admin"})
	if rec.Code != http.StatusOK {
		t.Fatalf("code %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "Sam Payee") || !strings.Contains(rec.Body.String(), "Boss Person") {
		t.Fatalf("payee must be hidden, admin shown: %s", rec.Body.String())
	}
	for _, u := range remoteUsersReport(t.Context(), dp) {
		if u.UserID == "p1" {
			t.Fatal("payee must not be reported to the cloud")
		}
	}
}

// Review finding (plugins-wire2): users is a shop-wide table the main till
// owns (ADR-0115). A payee created on a till that follows a main till would
// be pruned by the next admin-bundle pull while this till's own
// worker_allocations rows still name it, so the payout record would lose who
// was paid. Such a till creates nothing: it reuses a payee the main till
// already has, or tells the manager to create it there.
func TestTipsPayee_FollowingTillReusesWithoutForwarding_7247(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	var hits atomic.Int64
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	t.Cleanup(fake.Close)
	setReplicaSettings(t, dp.Settings, fake.URL, "b-123")
	mgr := &auth.User{ID: "mgr1", Role: "manager"}

	// The main till's payee arrived with the admin bundle: reuse it.
	if _, err := dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('p1','payee:sam jones','Sam Jones','payee',0)`); err != nil {
		t.Fatal(err)
	}
	rec := postPayee(mux, "sam jones", mgr)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"p1"`) || !strings.Contains(rec.Body.String(), `"created":false`) {
		t.Fatalf("synced payee must be reused: %d %s", rec.Code, rec.Body.String())
	}
	if hits.Load() != 0 {
		t.Fatalf("a reuse must send nothing to the main till, got %d requests", hits.Load())
	}
}

// ---- ut-docs#7310: payee creation on an additional till writes through ----

// newPayeeWriteThrough is an additional till (reports page, mgr1 manager)
// pointed at a REAL main till (registerSyncUsers, its own database, mgr1 a
// manager there too).
func newPayeeWriteThrough(t *testing.T) (*http.ServeMux, *common.Deps, *userSyncMain) {
	t.Helper()
	t.Setenv("UT_AUTH", "on")
	main := newUserSyncMain(t)
	insertTestUser(t, main.dp.Db, "mgr1", "mgr1", "Manager One", "manager")
	mux, dp := newReportsPageTestDeps(t)
	setReplicaSettings(t, dp.Settings, main.srv.URL, syncUsersBearer)
	return mux, dp, main
}

var wtMgr = auth.User{ID: "mgr1", Role: "manager"}

func wtCount(t *testing.T, dp *common.Deps, q string, args ...any) int {
	t.Helper()
	var n int
	if err := dp.Db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func wantPayeeRefused(t *testing.T, rec *httptest.ResponseRecorder, status int, key string) {
	t.Helper()
	if rec.Code != status || !strings.Contains(rec.Body.String(), httpx.T("en", key)) {
		t.Fatalf("status=%d body=%q, want %d with %q (%s)", rec.Code, rec.Body.String(), status, httpx.T("en", key), key)
	}
}

func TestPayeeCreateFromAdditionalTillWritesThrough_C11(t *testing.T) {
	mux, dp, main := newPayeeWriteThrough(t)
	rec := postPayee(mux, "Sam  Jones", &wtMgr)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"created":true`) {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var mainID, role string
	var active int
	var pin *string
	if err := main.dp.Db.QueryRow(`SELECT id, role, is_active, pin_hash FROM users WHERE display_name='Sam Jones'`).Scan(&mainID, &role, &active, &pin); err != nil {
		t.Fatalf("payee missing on the main till: %v", err)
	}
	if role != "payee" || active != 0 || pin != nil {
		t.Fatalf("main payee: role=%s active=%d pin=%v", role, active, pin)
	}
	var actor, payload string
	if n := wtCount(t, main.dp, `SELECT count(*) FROM audit_log WHERE action='tips_payee_created'`); n != 1 {
		t.Fatalf("main audit rows = %d, want 1", n)
	}
	_ = main.dp.Db.QueryRow(`SELECT actor_id, data_json FROM audit_log WHERE action='tips_payee_created'`).Scan(&actor, &payload)
	if actor != "mgr1" || strings.Contains(payload, "Sam") {
		t.Fatalf("audit actor=%q payload=%q", actor, payload)
	}
	if !strings.Contains(rec.Body.String(), mainID) {
		t.Fatalf("answer must carry the main till's id %s: %s", mainID, rec.Body.String())
	}
	if n := wtCount(t, dp, `SELECT count(*) FROM users WHERE id=? AND role='payee' AND is_active=0 AND pin_hash IS NULL`, mainID); n != 1 {
		t.Fatal("the additional till must hold the same payee id at once")
	}
	if n := wtCount(t, dp, `SELECT count(*) FROM audit_log WHERE action='tips_payee_created'`); n != 0 {
		t.Fatalf("no audit row belongs on the additional till, got %d", n)
	}
	// The next admin-bundle pull must leave the row as it is.
	if _, err := dp.Db.Exec(`INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES('wa1','tip','',?,500,'x','')`, mainID); err != nil {
		t.Fatal(err)
	}
	if n := wtCount(t, dp, `SELECT count(*) FROM users WHERE id=? AND role='payee'`, mainID); n != 1 {
		t.Fatal("payee not kept")
	}
}

func TestPayeeWriteThroughRefusedWhenMainUnreachable_C11(t *testing.T) {
	orig := userSyncProxyClient
	userSyncProxyClient = lantls.NewPeerClient(150 * time.Millisecond)
	t.Cleanup(func() { userSyncProxyClient = orig })
	const unreachable = "reports.tips.payee_main_till_unreachable"
	serve := func(h http.HandlerFunc) string {
		s := httptest.NewServer(h)
		t.Cleanup(s.Close)
		return s.URL
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()
	cases := []struct {
		name, url, bearer string
	}{
		{"closed server", closedURL, "b"},
		{"timeout", serve(func(w http.ResponseWriter, r *http.Request) { time.Sleep(600 * time.Millisecond) }), "b"},
		{"no bearer", serve(func(w http.ResponseWriter, r *http.Request) {}), ""},
		{"502 html", serve(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "<html>bad gateway</html>", 502) }), "b"},
		{"200 bad body", serve(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("not json")) }), "b"},
		{"200 not a payee", serve(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"data":{"id":"x1","username":"u","display_name":"Sam","role":"cashier","active":true,"has_pin":true,"created":true},"error":null}`))
		}), "b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("UT_AUTH", "on")
			mux, dp := newReportsPageTestDeps(t)
			setReplicaSettings(t, dp.Settings, tc.url, tc.bearer)
			wantPayeeRefused(t, postPayee(mux, "Sam", &wtMgr), http.StatusConflict, unreachable)
			if n := wtCount(t, dp, `SELECT count(*) FROM users WHERE role='payee' OR id='x1'`); n != 0 {
				t.Fatalf("local payee rows = %d, want 0", n)
			}
			if n := wtCount(t, dp, `SELECT count(*) FROM audit_log WHERE action='tips_payee_created'`); n != 0 {
				t.Fatalf("local audit rows = %d, want 0", n)
			}
		})
	}
}

func TestPayeeWriteThroughOldMainTillRefuses_C11(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"data":null,"error":{"code":"invalid_op","message":"unknown op"}}`))
	}))
	t.Cleanup(old.Close)
	mux, dp := newReportsPageTestDeps(t)
	setReplicaSettings(t, dp.Settings, old.URL, "b")
	wantPayeeRefused(t, postPayee(mux, "Sam", &wtMgr), http.StatusConflict, "reports.tips.payee_main_till_unreachable")
	if n := wtCount(t, dp, `SELECT count(*) FROM users WHERE role='payee'`); n != 0 {
		t.Fatalf("local payee rows = %d, want 0", n)
	}
}

func TestPayeeWriteThroughReuseWritesNothing_C11(t *testing.T) {
	mux, dp, main := newPayeeWriteThrough(t)
	// The payee exists on the main till but has not been pulled yet.
	if _, err := main.dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('p-main','payee:sam','Sam','payee',0)`); err != nil {
		t.Fatal(err)
	}
	rec := postPayee(mux, "SAM", &wtMgr)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"p-main"`) || !strings.Contains(rec.Body.String(), `"created":false`) {
		t.Fatalf("first: %d %s", rec.Code, rec.Body.String())
	}
	if n := wtCount(t, main.dp, `SELECT count(*) FROM audit_log WHERE action='tips_payee_created'`); n != 0 {
		t.Fatalf("main audit rows = %d, want 0", n)
	}
	if n := wtCount(t, dp, `SELECT count(*) FROM users WHERE id='p-main' AND role='payee'`); n != 1 {
		t.Fatal("local mirror must hold the id")
	}
	calls := main.calls.Load()
	if rec := postPayee(mux, "sam", &wtMgr); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"p-main"`) {
		t.Fatalf("second: %d %s", rec.Code, rec.Body.String())
	}
	if main.calls.Load() != calls {
		t.Fatal("a local reuse must send nothing to the main till")
	}
}

func TestPayeeWriteThroughMainRefusalsMapToKeys_C11(t *testing.T) {
	mux, dp, main := newPayeeWriteThrough(t)
	insertTestUser(t, main.dp.Db, "held-1", "held1", "Held Name", "cashier")
	insertTestUser(t, main.dp.Db, "payee:key", "payee:key", "Someone", "cashier")
	insertTestUser(t, main.dp.Db, "cash-1", "cash1", "Cash One", "cashier")
	wantPayeeRefused(t, postPayee(mux, "Held Name", &wtMgr), http.StatusConflict, "reports.tips.payee_name_held")
	wantPayeeRefused(t, postPayee(mux, "Key", &wtMgr), http.StatusConflict, "reports.tips.payee_key_held")
	wantPayeeRefused(t, postPayee(mux, "~oops", &wtMgr), http.StatusBadRequest, "reports.tips.payee_name_invalid")
	// The main till's own row for the acting user decides: a cashier there.
	if _, err := main.dp.Db.Exec(`UPDATE users SET role='cashier' WHERE id='mgr1'`); err != nil {
		t.Fatal(err)
	}
	wantPayeeRefused(t, postPayee(mux, "Fresh Name", &wtMgr), http.StatusForbidden, "reports.tips.payee_forbidden")
	if n := wtCount(t, dp, `SELECT count(*) FROM users WHERE role='payee'`); n != 0 {
		t.Fatalf("local payee rows = %d, want 0", n)
	}
}

func TestPayeeWriteThroughMirrorFailureAnswers500_C11(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"id":"loc-1","username":"payee:sam","display_name":"Sam","role":"payee","active":false,"has_pin":false,"created":true},"error":null}`))
	}))
	t.Cleanup(fake.Close)
	mux, dp := newReportsPageTestDeps(t)
	setReplicaSettings(t, dp.Settings, fake.URL, "b")
	// The answered id belongs to a local login: the mirror must refuse it.
	if _, err := dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('loc-1','locallogin','Local Login','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	wantPayeeRefused(t, postPayee(mux, "Sam", &wtMgr), http.StatusInternalServerError, "reports.tips.error.save")
	if n := wtCount(t, dp, `SELECT count(*) FROM users WHERE role='payee'`); n != 0 {
		t.Fatalf("local payee rows = %d, want 0", n)
	}
}

// Tester (ut-docs#7310): refusals decided by the main till write nothing on
// EITHER till, and a session user the main till does not know (a forged or
// not-yet-synced actor id) is refused there, not trusted from this till.
func TestPayeeWriteThroughRefusalsWriteNothingOnEitherTill_7310(t *testing.T) {
	mux, dp, main := newPayeeWriteThrough(t)
	insertTestUser(t, main.dp.Db, "held-1", "held1", "Held Name", "cashier")
	insertTestUser(t, main.dp.Db, "payee:key", "payee:key", "Someone", "cashier")
	wantPayeeRefused(t, postPayee(mux, "Held Name", &wtMgr), http.StatusConflict, "reports.tips.payee_name_held")
	wantPayeeRefused(t, postPayee(mux, "Key", &wtMgr), http.StatusConflict, "reports.tips.payee_key_held")
	wantPayeeRefused(t, postPayee(mux, "~oops", &wtMgr), http.StatusBadRequest, "reports.tips.payee_name_invalid")
	// Manager on THIS till (session role), unknown on the main till.
	ghost := auth.User{ID: "ghost-mgr", Role: "manager"}
	wantPayeeRefused(t, postPayee(mux, "Fresh Name", &ghost), http.StatusForbidden, "reports.tips.payee_forbidden")
	// held, key and ghost are decided by the main till; "~oops" is refused
	// locally by FindPayee's name check before anything is sent.
	if c := main.calls.Load(); c != 3 {
		t.Fatalf("main till calls = %d, want 3", c)
	}
	for _, db := range []*common.Deps{dp, main.dp} {
		if n := wtCount(t, db, `SELECT count(*) FROM users WHERE role='payee'`); n != 0 {
			t.Fatalf("payee rows = %d, want 0", n)
		}
		if n := wtCount(t, db, `SELECT count(*) FROM audit_log WHERE action='tips_payee_created'`); n != 0 {
			t.Fatalf("audit rows = %d, want 0", n)
		}
	}
}

// Tester (ut-docs#7310): every main-till refusal code maps to its own
// sentence; anything else (old main's invalid_op, replica, 5xx with a code,
// transport failure, a foreign error) is the unreachable sentence.
func TestPayeeSyncRefusalMapping_7310(t *testing.T) {
	cases := []struct {
		err    error
		status int
		key    string
	}{
		{&errUserSync{Status: 409, Code: "payee_name_held"}, http.StatusConflict, "reports.tips.payee_name_held"},
		{&errUserSync{Status: 409, Code: "payee_key_held"}, http.StatusConflict, "reports.tips.payee_key_held"},
		{&errUserSync{Status: 400, Code: "payee_name_invalid"}, http.StatusBadRequest, "reports.tips.payee_name_invalid"},
		{&errUserSync{Status: 403, Code: "forbidden"}, http.StatusForbidden, "reports.tips.payee_forbidden"},
		{&errUserSync{Status: 400, Code: "unknown_actor"}, http.StatusForbidden, "reports.tips.payee_forbidden"},
		{&errUserSync{Status: 400, Code: "invalid_op"}, http.StatusConflict, "reports.tips.payee_main_till_unreachable"},
		{&errUserSync{Status: 409, Code: "replica"}, http.StatusConflict, "reports.tips.payee_main_till_unreachable"},
		{&errUserSync{Status: 500}, http.StatusConflict, "reports.tips.payee_main_till_unreachable"},
		{&errUserSync{}, http.StatusConflict, "reports.tips.payee_main_till_unreachable"},
		{errors.New("boom"), http.StatusConflict, "reports.tips.payee_main_till_unreachable"},
	}
	for _, c := range cases {
		if st, key := payeeSyncRefusal(c.err); st != c.status || key != c.key {
			t.Errorf("%v: got %d %s, want %d %s", c.err, st, key, c.status, c.key)
		}
		if httpx.T("en", c.key) == c.key {
			t.Errorf("key %s missing from en.json", c.key)
		}
	}
}
