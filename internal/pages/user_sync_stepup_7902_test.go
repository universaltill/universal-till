package pages

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
)

// ut-docs#7902: an additional till whose main till answers
// operator_proof_required to a session-allowed change asks the operator for
// their PIN in the existing in-place dialog, verifies it locally
// (checkStepUp) and only then forwards it as actor_pin. Main till flag ON,
// pinned TLS, as in the #7416 tests.

var super1 = auth.User{ID: "sa-1", Role: "super_admin", DisplayName: "Super One"}

func postFormHdr(mux *http.ServeMux, path string, form url.Values, user *auth.User, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if user != nil {
		req = auth.WithUser(req, *user)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func wantProofPrompt(t *testing.T, rec *httptest.ResponseRecorder, errKey string) {
	t.Helper()
	body := rec.Body.String()
	if rec.Code != http.StatusOK || rec.Header().Get("X-UT-Response") != "elevation-prompt" {
		t.Fatalf("status=%d X-UT-Response=%q body=%q, want the PIN prompt", rec.Code, rec.Header().Get("X-UT-Response"), body)
	}
	if !strings.Contains(body, httpx.T("en", "users.proof.prompt_title")) || strings.Contains(body, httpx.T("en", "elevation.prompt_title")) {
		t.Fatalf("prompt is not in step-up wording:\n%s", body)
	}
	if errKey != "" && !strings.Contains(body, html.EscapeString(httpx.T("en", errKey))) {
		t.Fatalf("prompt lacks %s:\n%s", errKey, body)
	}
	if strings.Contains(body, "showModal") {
		t.Fatal("prompt uses showModal")
	}
}

func mainSawNothing(t *testing.T, rec *bodyRecorder) {
	t.Helper()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.bodies) != 0 {
		t.Fatalf("%d request(s) reached the main till, want none", len(rec.bodies))
	}
}

func createForm(pin string) url.Values {
	f := url.Values{"username": {"rana"}, "display_name": {"Rana"}, "role": {"cashier"}}
	if pin != "" {
		f.Set("override_pin", pin)
	}
	return f
}

// T1 + T2: no PIN -> prompt (main saw the PIN-less try), own PIN -> created.
func TestUserStepUp_CreatePromptsThenAppliesWithOwnPIN_7902(t *testing.T) {
	main, rec, plain := pinnedProofMain(t)
	mux, dp := newUserSyncReplica(t, main, plain)

	r1 := postForm(mux, "/api/users", createForm(""), &admin1)
	wantProofPrompt(t, r1, "")
	b := r1.Body.String()
	for _, want := range []string{`name="username" value="rana"`, `name="display_name" value="Rana"`, `name="role" value="cashier"`} {
		if !strings.Contains(b, want) {
			t.Errorf("prompt lacks hidden field %s", want)
		}
	}
	if strings.Contains(b, `value="7391"`) {
		t.Error("PIN echoed")
	}
	if taken, _ := authRepoTaken(t, main, "rana"); taken {
		t.Fatal("user created before the PIN")
	}
	var n int
	_ = dp.Db.QueryRow(`SELECT COUNT(*) FROM users WHERE username = 'rana'`).Scan(&n)
	if n != 0 {
		t.Fatal("this till wrote before the PIN")
	}

	r2 := postForm(mux, "/api/users", createForm(proofAdminPIN), &admin1)
	wantUsersOK(t, r2)
	body, wasTLS := rec.last(t)
	if !wasTLS || !strings.Contains(body, `"actor_pin":"7391"`) || !strings.Contains(body, `"actor_id":"adm-1"`) {
		t.Fatalf("main did not get actor_pin/actor_id over TLS (tls=%v)", wasTLS)
	}
	var id string
	if err := dp.Db.QueryRow(`SELECT id FROM users WHERE username = 'rana'`).Scan(&id); err != nil {
		t.Fatalf("not mirrored: %v", err)
	}
	assertUserAudit(t, dp, "adm-1", id, "user_create")
	assertUserAudit(t, main.dp, "adm-1", id, "user_create")
}

func authRepoTaken(t *testing.T, m *userSyncMain, name string) (bool, error) {
	t.Helper()
	var n int
	err := m.dp.Db.QueryRow(`SELECT COUNT(*) FROM users WHERE username = ?`, name).Scan(&n)
	return n > 0, err
}

// T3: wrong PIN -> prompt with invalid_pin, nothing sent.
func TestUserStepUp_WrongPINReprompts_NothingSent_7902(t *testing.T) {
	main, rec, plain := pinnedProofMain(t)
	mux, _ := newUserSyncReplica(t, main, plain)
	r := postForm(mux, "/api/users", createForm("1111"), &admin1)
	wantProofPrompt(t, r, "elevation.error_invalid_pin")
	mainSawNothing(t, rec)
}

// T4: cross-site -> refused, nothing sent.
func TestUserStepUp_CrossSiteRefused_7902(t *testing.T) {
	main, rec, plain := pinnedProofMain(t)
	mux, _ := newUserSyncReplica(t, main, plain)
	for _, h := range []map[string]string{{"Sec-Fetch-Site": "cross-site"}, {"Origin": "https://evil.example"}} {
		r := postFormHdr(mux, "/api/users", createForm(proofAdminPIN), &admin1, h)
		wantProofPrompt(t, r, "elevation.error_unavailable")
	}
	mainSawNothing(t, rec)
}

// T5: pin / active / role, and role to super_admin.
func TestUserStepUp_OtherOps_7902(t *testing.T) {
	cases := []struct {
		name, path string
		form       url.Values
		applied    func(t *testing.T, m *userSyncMain) bool
	}{
		{"pin", "/api/users/c-1/pin", url.Values{"pin": {"4455"}}, func(t *testing.T, m *userSyncMain) bool {
			return auth.VerifyPIN("4455", mustGetUser(t, m.dp, "c-1").PinHash)
		}},
		{"active", "/api/users/c-1/active", url.Values{"active": {"0"}}, func(t *testing.T, m *userSyncMain) bool { return !mustGetUser(t, m.dp, "c-1").IsActive }},
		{"role", "/api/users/c-1/role", url.Values{"role": {"manager"}}, func(t *testing.T, m *userSyncMain) bool { return mustGetUser(t, m.dp, "c-1").Role == "manager" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			main, rec, plain := pinnedProofMain(t)
			mux, dp := newUserSyncReplica(t, main, plain)
			seedBoth(t, main, dp, "c-1", "cara", "Cara", "cashier", "")
			wantProofPrompt(t, postForm(mux, tc.path, tc.form, &admin1), "")
			f := url.Values{"override_pin": {proofAdminPIN}}
			for k, v := range tc.form {
				f[k] = v
			}
			wantUsersOK(t, postForm(mux, tc.path, f, &admin1))
			body, _ := rec.last(t)
			if !strings.Contains(body, `"actor_pin":"7391"`) || !tc.applied(t, main) {
				t.Fatalf("%s: not applied with actor_pin (body %s)", tc.name, body)
			}
		})
	}
	t.Run("role to super_admin", func(t *testing.T) {
		main, rec, plain := pinnedProofMain(t)
		mux, dp := newUserSyncReplica(t, main, plain)
		seedBoth(t, main, dp, "sa-1", "sa1", "Super One", "super_admin", mustHashPIN(proofSuperPIN))
		seedBoth(t, main, dp, "c-1", "cara", "Cara", "cashier", "")
		form := func(pin string) url.Values { return url.Values{"role": {"super_admin"}, "override_pin": {pin}} }
		// a manager/admin PIN does not hold permission_management
		wantProofPrompt(t, postForm(mux, "/api/users/c-1/role", form(proofAdminPIN), &super1), "elevation.error_insufficient_role")
		mainSawNothing(t, rec)
		wantUsersOK(t, postForm(mux, "/api/users/c-1/role", form(proofSuperPIN), &super1))
		if mustGetUser(t, main.dp, "c-1").Role != "super_admin" {
			t.Fatal("not applied on main")
		}
	})
}

// T6: promote answers through the htmx protocol.
func TestUserStepUp_Promote_7902(t *testing.T) {
	main, rec, plain := pinnedProofMain(t)
	mux, dp := newUserSyncReplica(t, main, plain)
	seedBoth(t, main, dp, "sa-1", "sa1", "Super One", "super_admin", mustHashPIN(proofSuperPIN))
	seedBoth(t, main, dp, "m-1", "mo", "Mo", "manager", "")
	wantProofPrompt(t, postForm(mux, "/api/users/m-1/promote-super-admin", nil, &super1), "")
	wantProofPrompt(t, postForm(mux, "/api/users/m-1/promote-super-admin", url.Values{"override_pin": {proofAdminPIN}}, &super1), "elevation.error_insufficient_role")
	wantUsersOK(t, postForm(mux, "/api/users/m-1/promote-super-admin", url.Values{"override_pin": {proofSuperPIN}}, &super1))
	body, _ := rec.last(t)
	if !strings.Contains(body, `"actor_pin":"583920"`) || !strings.Contains(body, `"actor_id":"sa-1"`) {
		t.Fatalf("promote did not carry the PIN: %s", body)
	}
	if mustGetUser(t, main.dp, "m-1").Role != "super_admin" || mustGetUser(t, dp, "m-1").Role != "super_admin" {
		t.Fatal("promotion not applied and mirrored")
	}
	assertUserAudit(t, dp, "sa-1", "m-1", "user_role_changed")
}

// T7: switch off / main till itself: no prompt, no step-up.
func TestUserStepUp_SwitchOffAndMainTill_7902(t *testing.T) {
	main, _, plain := pinnedProofMain(t)
	setProofFlag(t, main.dp, "false")
	mux, _ := newUserSyncReplica(t, main, plain)
	wantUsersOK(t, postForm(mux, "/api/users", createForm(""), &admin1))

	mux2, _, dp2 := newAuthTestMux(t)
	insertTestUserWithPIN(t, dp2.Db, "adm-1", "adm1", "Admin One", "admin", mustHashPIN(proofAdminPIN))
	// A stray override_pin on a session-allowed request on the main till is ignored.
	wantUsersOK(t, postForm(mux2, "/api/users", createForm("1111"), &admin1))
}

// T8: main rejects a locally-valid PIN (stale replica hash) -> inline, no prompt.
func TestUserStepUp_MainRejectsPIN_Inline_7902(t *testing.T) {
	main, _, plain := pinnedProofMain(t)
	mux, _ := newUserSyncReplica(t, main, plain)
	if _, err := main.dp.Db.Exec(`UPDATE users SET pin_hash = ? WHERE id = 'adm-1'`, mustHashPIN("246813")); err != nil {
		t.Fatal(err)
	}
	r := postForm(mux, "/api/users", createForm(proofAdminPIN), &admin1)
	wantUsersRefused(t, r, "users.error.main_till_proof_invalid")
	if strings.Contains(r.Body.String(), "users.proof") || r.Header().Get("X-UT-Response") == "elevation-prompt" {
		t.Fatal("prompt loop")
	}
}

// T9: the typed PIN never reaches a log or a response body.
func TestUserStepUp_NeverLogsPIN_7902(t *testing.T) {
	var buf lockedBuffer
	t.Cleanup(logging.CaptureForTest(&buf))
	main, _, plain := pinnedProofMain(t)
	mux, _ := newUserSyncReplica(t, main, plain)
	ok := postForm(mux, "/api/users", createForm(proofAdminPIN), &admin1)
	wantUsersOK(t, ok)
	_ = main.dp.Db // keep
	if _, err := main.dp.Db.Exec(`UPDATE users SET pin_hash = ? WHERE id = 'adm-1'`, mustHashPIN("246813")); err != nil {
		t.Fatal(err)
	}
	bad := postForm(mux, "/api/users", url.Values{"username": {"zed"}, "display_name": {"Zed"}, "role": {"cashier"}, "override_pin": {proofAdminPIN}}, &admin1)
	for _, s := range []string{buf.String(), ok.Body.String(), bad.Body.String()} {
		if strings.Contains(s, proofAdminPIN) || strings.Contains(s, "actor_pin") {
			t.Fatalf("PIN leaked:\n%s", s)
		}
	}
}

// Template: proof mode swaps the wording, keeps .show().
func TestElevationPrompt_ProofMode_7902(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/users", nil)
	renderUserPrompt(w, r, true, "/api/users", "#user-dialog-msg", "Sum.", nil, elevationCheck{})
	b := w.Body.String()
	for _, k := range []string{"users.proof.prompt_title", "users.proof.prompt_help", "users.proof.pin_label", "users.proof.hint"} {
		if !strings.Contains(b, httpx.T("en", k)) {
			t.Errorf("missing %s", k)
		}
	}
	if strings.Contains(b, httpx.T("en", "elevation.prompt_title")) || !strings.Contains(b, ".show()") || strings.Contains(b, "showModal") {
		t.Fatalf("bad proof template:\n%s", b)
	}
}

// T10 (review M1): an admin may set a super_admin's PIN (local canManage and
// the main till's authorizeUserChange both allow it), so the step-up for
// /pin and /active uses user_management, not permission_management.
func TestUserStepUp_AdminSetsSuperAdminPIN_7902(t *testing.T) {
	main, rec, plain := pinnedProofMain(t)
	mux, dp := newUserSyncReplica(t, main, plain)
	seedBoth(t, main, dp, "sa-1", "sa1", "Super One", "super_admin", mustHashPIN(proofSuperPIN))
	wantProofPrompt(t, postForm(mux, "/api/users/sa-1/pin", url.Values{"pin": {"4455"}}, &admin1), "")
	wantUsersOK(t, postForm(mux, "/api/users/sa-1/pin", url.Values{"pin": {"4455"}, "override_pin": {proofAdminPIN}}, &admin1))
	body, _ := rec.last(t)
	if !strings.Contains(body, `"actor_pin":"7391"`) || !auth.VerifyPIN("4455", mustGetUser(t, main.dp, "sa-1").PinHash) {
		t.Fatalf("super_admin PIN not set with admin actor_pin (body %s)", body)
	}
}
