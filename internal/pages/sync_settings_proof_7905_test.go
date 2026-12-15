package pages

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7905 / ADR-0115 §1 amendment (2026-12-11): with
// settings.apply_elevation_required on, the main till verifies the PIN of
// the operator holding "settings" (the approver when approver_id is set,
// else the actor) on /api/sync/settings/apply, over pinned TLS only, behind
// the same per-till limiter as users/apply. The PINs below are test data.
const (
	settingsProofAdminPIN    = "7391" // adm-1, m-1, c-1 (newSyncSettingsTestDeps)
	settingsProofApproverPIN = "5522" // ap-1 (admin)
	settingsProofCashierPIN  = "6633" // cs-1 (cashier)
)

const keyAudit = "settings_apply_proof_refused"

func setSettingsProofFlag(t *testing.T, dp *common.Deps, v string) {
	t.Helper()
	if err := dp.Settings.Set(t.Context(), common.KeySettingsApplyProofRequired, v); err != nil {
		t.Fatal(err)
	}
}

func postSyncSettingsApplyTLS(mux *http.ServeMux, body, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/sync/settings/apply", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.TLS = &tls.ConnectionState{}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// settingsProofFixture is a main till with the switch ON, a fake-clock
// limiter, and: ap-1 (admin, PIN 5522), cs-1 (cashier, PIN 6633), pl-1
// (admin without a PIN), in-1 (inactive admin with a PIN).
func settingsProofFixture(t *testing.T) *syncSettingsMain {
	t.Helper()
	m := newSyncSettingsTestDeps(t)
	ap, _ := auth.HashPIN(settingsProofApproverPIN)
	insertTestUserWithPIN(t, m.dp.Db, "ap-1", "ap1", "Approver", "admin", ap)
	cs, _ := auth.HashPIN(settingsProofCashierPIN)
	insertTestUserWithPIN(t, m.dp.Db, "cs-1", "cs1", "Cashier", "cashier", cs)
	insertTestUserWithPIN(t, m.dp.Db, "pl-1", "pl1", "No PIN", "admin", "")
	in, _ := auth.HashPIN("9911")
	insertTestUserWithPIN(t, m.dp.Db, "in-1", "in1", "Inactive", "admin", in)
	if err := data.NewAuthRepo(m.dp.Db).SetUserActive(t.Context(), "in-1", false); err != nil {
		t.Fatal(err)
	}
	setSettingsProofFlag(t, m.dp, "true")
	useProofLimiter(t)
	return m
}

func settingsProofBody(t *testing.T, actor, approver, pin string) string {
	t.Helper()
	return settingsApplyBody(t, syncSettingsApplyRequest{
		Settings: one(common.KeyStoreName, "Corner Shop"), ActorID: actor, ApproverID: approver, ActorPIN: pin,
	})
}

func TestSyncSettingsProof_FlagOff_IgnoresActorPIN_7905(t *testing.T) {
	for _, flag := range []string{"", "false", "yes"} {
		m := newSyncSettingsTestDeps(t)
		lim, _ := useProofLimiter(t)
		if flag != "" {
			setSettingsProofFlag(t, m.dp, flag)
		}
		rec := postSyncSettingsApply(m.mux, settingsProofBody(t, "adm-1", "", "0000"), syncSettingsBearer)
		if rec.Code != http.StatusOK {
			t.Fatalf("flag=%q: status %d body %q, want 200 (actor_pin ignored)", flag, rec.Code, rec.Body.String())
		}
		if len(lim.m) != 0 {
			t.Fatalf("flag=%q: limiter was touched", flag)
		}
	}
}

func TestSyncSettingsProof_FlagOn_PlainHTTPRefusedBeforePIN_7905(t *testing.T) {
	m := settingsProofFixture(t)
	rec := postSyncSettingsApply(m.mux, settingsProofBody(t, "adm-1", "", settingsProofAdminPIN), syncSettingsBearer)
	wantSyncSettingsError(t, rec, http.StatusForbidden, "tls_required")
	if got := mustSetting(t, m.dp, common.KeyStoreName); got != "" {
		t.Fatalf("store.name = %q written over plain HTTP", got)
	}
	if proofAuditCount(t, m.dp, keyAudit) != 0 || proofAuditCount(t, m.dp, "setting_changed_via_till") != 0 {
		t.Fatal("an audit row was written for a plain-HTTP refusal")
	}
	if len(userApplyProofLimiter.m) != 0 {
		t.Fatal("the limiter was touched before the transport check")
	}
}

func TestSyncSettingsProof_FlagOn_NoPINRefused_7905(t *testing.T) {
	m := settingsProofFixture(t)
	rec := postSyncSettingsApplyTLS(m.mux, settingsProofBody(t, "adm-1", "", ""), syncSettingsBearer)
	wantSyncSettingsError(t, rec, http.StatusForbidden, "operator_proof_required")
	if got := mustSetting(t, m.dp, common.KeyStoreName); got != "" {
		t.Fatalf("store.name = %q written without a PIN", got)
	}
	if len(userApplyProofLimiter.m) != 0 {
		t.Fatal("a PIN-less request consumed a guess")
	}
}

func TestSyncSettingsProof_FlagOn_SystemAndKioskNeverProve_7905(t *testing.T) {
	m := settingsProofFixture(t)
	h, _ := auth.HashPIN("2468")
	if _, err := m.dp.Db.Exec(`UPDATE users SET pin_hash=?, is_active=1, role='admin' WHERE id IN ('system','kiosk')`, h); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"system", "kiosk"} {
		rec := postSyncSettingsApplyTLS(m.mux, settingsProofBody(t, who, "", "2468"), syncSettingsBearer)
		wantSyncSettingsError(t, rec, http.StatusForbidden, "operator_proof_invalid")
	}
	if got := mustSetting(t, m.dp, common.KeyStoreName); got != "" {
		t.Fatalf("store.name = %q written by system/kiosk", got)
	}
}

func TestSyncSettingsProof_FlagOn_ForgedProofsRefused_7905(t *testing.T) {
	m := settingsProofFixture(t)
	cases := []struct{ name, actor, pin string }{
		{"wrong pin", "adm-1", "0000"},
		{"actors pin for another user", "ap-1", settingsProofAdminPIN},
		{"inactive", "in-1", "9911"},
		{"pin-less", "pl-1", "1234"},
	}
	for i, c := range cases {
		rec := postSyncSettingsApplyTLS(m.mux, settingsProofBody(t, c.actor, "", c.pin), syncSettingsBearer)
		wantSyncSettingsError(t, rec, http.StatusForbidden, "operator_proof_invalid")
		if n := proofAuditCount(t, m.dp, keyAudit); n != i+1 {
			t.Fatalf("%s: %d refusal rows, want %d (exactly one per attempt)", c.name, n, i+1)
		}
	}
	var payload string
	if err := m.dp.Db.QueryRow(`SELECT COALESCE(data_json,'') FROM audit_log WHERE action = ? AND actor_id='adm-1'`, keyAudit).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload, common.KeyStoreName) || !strings.Contains(payload, "operator_proof_invalid") {
		t.Fatalf("payload %q lacks the key name or code", payload)
	}
	for _, leak := range []string{"Corner Shop", "0000", "actor_pin"} {
		if strings.Contains(payload, leak) {
			t.Fatalf("refusal audit leaks %q: %s", leak, payload)
		}
	}
	if got := mustSetting(t, m.dp, common.KeyStoreName); got != "" {
		t.Fatalf("store.name = %q written by a forged proof", got)
	}
}

func TestSyncSettingsProof_FlagOn_ValidActorPINApplies_7905(t *testing.T) {
	m := settingsProofFixture(t)
	rec := postSyncSettingsApplyTLS(m.mux, settingsProofBody(t, "adm-1", "", settingsProofAdminPIN), syncSettingsBearer)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %q", rec.Code, rec.Body.String())
	}
	if got := mustSetting(t, m.dp, common.KeyStoreName); got != "Corner Shop" {
		t.Fatalf("store.name = %q, want Corner Shop", got)
	}
	if proofAuditCount(t, m.dp, "setting_changed_via_till") != 1 {
		t.Fatal("no setting_changed_via_till row")
	}
}

func TestSyncSettingsProof_FlagOn_ApproverPINProves_7905(t *testing.T) {
	m := settingsProofFixture(t)
	// The cashier is the actor; the approver (admin ap-1) holds settings.
	rec := postSyncSettingsApplyTLS(m.mux, settingsProofBody(t, "cs-1", "ap-1", settingsProofCashierPIN), syncSettingsBearer)
	wantSyncSettingsError(t, rec, http.StatusForbidden, "operator_proof_invalid")
	rec = postSyncSettingsApplyTLS(m.mux, settingsProofBody(t, "cs-1", "ap-1", settingsProofApproverPIN), syncSettingsBearer)
	if rec.Code != http.StatusOK {
		t.Fatalf("approver PIN: status %d body %q", rec.Code, rec.Body.String())
	}
	if got := mustSetting(t, m.dp, common.KeyStoreName); got != "Corner Shop" {
		t.Fatalf("store.name = %q", got)
	}
	var payload string
	if err := m.dp.Db.QueryRow(`SELECT COALESCE(data_json,'') FROM audit_log WHERE action = ?`, keyAudit).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload, `"actor":"cs-1"`) {
		t.Fatalf("refusal payload %q does not name the actor", payload)
	}
}

func TestSyncSettingsProof_FlagOn_NoSettingsPermissionStillForbidden_7905(t *testing.T) {
	m := settingsProofFixture(t)
	rec := postSyncSettingsApplyTLS(m.mux, settingsProofBody(t, "cs-1", "", settingsProofCashierPIN), syncSettingsBearer)
	wantSyncSettingsError(t, rec, http.StatusForbidden, "forbidden")
}

func TestSyncSettingsProof_FlagOn_ElevatedFiscalKeyForbidden_7905(t *testing.T) {
	type tc struct {
		name string
		req  syncSettingsApplyRequest
		seed func(t *testing.T, m *syncSettingsMain)
		held func(t *testing.T, m *syncSettingsMain) bool
	}
	cases := []tc{
		{"override clear", syncSettingsApplyRequest{Settings: one(fiscal.KeyOverrideUntil, "")}, nil, nil},
		{"system of record", syncSettingsApplyRequest{Settings: one(fiscal.KeySystemOfRecord, "")}, nil, nil},
		{"country change", syncSettingsApplyRequest{Settings: one(common.KeyCountry, "GB")},
			func(t *testing.T, m *syncSettingsMain) { seedMainCountry(t, m.dp, "DE", true) },
			func(t *testing.T, m *syncSettingsMain) bool { return mustSetting(t, m.dp, common.KeyCountry) == "DE" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Switch ON, approver != actor: the actor is not the proven
			// operator, so no fiscal authority.
			m := settingsProofFixture(t)
			if c.seed != nil {
				c.seed(t, m)
			}
			in := c.req
			in.ActorID, in.ApproverID, in.ActorPIN = "adm-1", "ap-1", settingsProofApproverPIN
			wantSyncSettingsError(t, postSyncSettingsApplyTLS(m.mux, settingsApplyBody(t, in), syncSettingsBearer), http.StatusForbidden, "forbidden")
			if c.held != nil && !c.held(t, m) {
				t.Fatal("refused change was written")
			}
			if proofAuditCount(t, m.dp, "setting_changed_via_till") != 0 {
				t.Fatal("a refused change was audited as applied")
			}
			// Same actor proves itself: allowed.
			in.ApproverID, in.ActorPIN = "", settingsProofAdminPIN
			if rec := postSyncSettingsApplyTLS(m.mux, settingsApplyBody(t, in), syncSettingsBearer); rec.Code != http.StatusOK {
				t.Fatalf("self-proven actor: status %d body %q", rec.Code, rec.Body.String())
			}
		})
	}
	t.Run("switch off behaves as today", func(t *testing.T) {
		m := newSyncSettingsTestDeps(t)
		insertTestUserWithPIN(t, m.dp.Db, "ap-1", "ap1", "Approver", "admin", "")
		in := syncSettingsApplyRequest{Settings: one(fiscal.KeyOverrideUntil, ""), ActorID: "adm-1", ApproverID: "ap-1"}
		if rec := postSyncSettingsApply(m.mux, settingsApplyBody(t, in), syncSettingsBearer); rec.Code != http.StatusOK {
			t.Fatalf("switch off: status %d body %q", rec.Code, rec.Body.String())
		}
	})
}

func TestSyncSettingsProof_LockoutSharedWithUsersApply_7905(t *testing.T) {
	m := settingsProofFixture(t)
	registerSyncUsers(m.mux, m.dp)
	setProofFlag(t, m.dp, "true")
	lim, clk := useProofLimiter(t)

	usersBad := applyBody(t, syncUserApplyRequest{Op: "set_role", UserID: "c-1", Role: "manager", ActorID: "adm-1", ActorPIN: "0000"})
	for i := 0; i < 3; i++ {
		if rec := postSyncUserApplyTLS(m.mux, usersBad, syncSettingsBearer); rec.Code != http.StatusForbidden {
			t.Fatalf("users bad %d: %d", i, rec.Code)
		}
	}
	for i := 0; i < 2; i++ {
		wantSyncSettingsError(t, postSyncSettingsApplyTLS(m.mux, settingsProofBody(t, "adm-1", "", "0000"), syncSettingsBearer),
			http.StatusForbidden, "operator_proof_invalid")
	}
	// Sixth attempt: locked, answered before any PBKDF2, even with the right PIN.
	rec := postSyncSettingsApplyTLS(m.mux, settingsProofBody(t, "adm-1", "", settingsProofAdminPIN), syncSettingsBearer)
	wantSyncSettingsError(t, rec, http.StatusTooManyRequests, "operator_proof_locked")
	if secs, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || secs < 1 {
		t.Fatalf("Retry-After = %q", rec.Header().Get("Retry-After"))
	}
	if n := proofAuditCount(t, m.dp, "settings_apply_proof_locked_out") + proofAuditCount(t, m.dp, "user_apply_proof_locked_out"); n != 1 {
		t.Fatalf("%d locked_out rows, want exactly one", n)
	}
	if ok, _ := lim.begin("some-other-till"); !ok {
		t.Fatal("another till's bucket was locked")
	}
	// The main till's own login is unaffected.
	svc := auth.NewService(m.dp.Db)
	if _, _, err := svc.Login(t.Context(), settingsProofAdminPIN); err != nil {
		t.Fatalf("login after a proof lockout: %v", err)
	}
	clk.advance(proofLockBase + time.Second)
	if rec := postSyncSettingsApplyTLS(m.mux, settingsProofBody(t, "adm-1", "", settingsProofAdminPIN), syncSettingsBearer); rec.Code != http.StatusOK {
		t.Fatalf("after the lockout: %d %q", rec.Code, rec.Body.String())
	}
}

func TestSyncSettingsApply_RefusesSettingsApplyProofKey_7905(t *testing.T) {
	m := newSyncSettingsTestDeps(t)
	if err := m.dp.Settings.Set(t.Context(), common.KeySettingsApplyProofRequired, "true"); err != nil {
		t.Fatal(err)
	}
	useProofLimiter(t)
	body := settingsApplyBody(t, syncSettingsApplyRequest{Settings: one(common.KeySettingsApplyProofRequired, "false"), ActorID: "adm-1", ActorPIN: settingsProofAdminPIN})
	wantSyncSettingsError(t, postSyncSettingsApplyTLS(m.mux, body, syncSettingsBearer), http.StatusConflict, "main_till_only")
	if got := mustSetting(t, m.dp, common.KeySettingsApplyProofRequired); got != "true" {
		t.Fatalf("switch = %q after a refused apply, want true", got)
	}
	mixed := settingsApplyBody(t, syncSettingsApplyRequest{ActorID: "adm-1", ActorPIN: settingsProofAdminPIN, Settings: []syncSettingKV{
		{Key: common.KeyStoreName, Value: "Corner Shop"},
		{Key: common.KeySettingsApplyProofRequired, Value: "false"},
	}})
	wantSyncSettingsError(t, postSyncSettingsApplyTLS(m.mux, mixed, syncSettingsBearer), http.StatusConflict, "main_till_only")
	if got := mustSetting(t, m.dp, common.KeyStoreName); got != "" {
		t.Fatalf("store.name = %q written by a refused batch", got)
	}
}

func TestSyncSettingsProof_FlagValues_7905(t *testing.T) {
	m := newSyncSettingsTestDeps(t)
	if m.dp.SettingsApplyProofRequired(t.Context()) {
		t.Fatal("unset must be off")
	}
	for _, tc := range []struct {
		v    string
		want bool
	}{{"1", true}, {"true", true}, {"on", true}, {" TRUE ", true}, {"yes", false}, {"", false}, {"0", false}, {"off", false}} {
		setSettingsProofFlag(t, m.dp, tc.v)
		if got := m.dp.SettingsApplyProofRequired(t.Context()); got != tc.want {
			t.Errorf("SettingsApplyProofRequired(%q) = %v, want %v", tc.v, got, tc.want)
		}
	}
}

func TestSyncSettingsProof_NeverLogsPIN_7905(t *testing.T) {
	var buf lockedBuffer
	t.Cleanup(logging.CaptureForTest(&buf))
	m := settingsProofFixture(t)
	const wrong = "194562"
	rec := postSyncSettingsApplyTLS(m.mux, settingsProofBody(t, "adm-1", "", wrong), syncSettingsBearer)
	wantSyncSettingsError(t, rec, http.StatusForbidden, "operator_proof_invalid")
	if strings.Contains(rec.Body.String(), wrong) {
		t.Fatal("response body echoes the PIN")
	}
	ok := postSyncSettingsApplyTLS(m.mux, settingsProofBody(t, "adm-1", "", settingsProofAdminPIN), syncSettingsBearer)
	if ok.Code != http.StatusOK {
		t.Fatalf("valid: %d", ok.Code)
	}
	out := buf.String()
	if !strings.Contains(out, "refused (operator_proof_invalid)") {
		t.Fatalf("log capture did not see the refusal line:\n%s", out)
	}
	secrets := []string{wrong, settingsProofAdminPIN, "actor_pin"}
	for _, s := range secrets {
		// A whole-token match: a random till UUID in the log can contain a
		// short numeric PIN by chance ("73915182-..." holds "7391").
		leak := regexp.MustCompile(`(?:^|[^0-9A-Za-z-])` + regexp.QuoteMeta(s) + `(?:[^0-9A-Za-z-]|$)`)
		if leak.MatchString(out) {
			t.Fatalf("log output leaks %q:\n%s", s, out)
		}
	}
	rows, err := m.dp.Db.Query(`SELECT COALESCE(actor_id,''),entity_type,entity_id,action,COALESCE(data_json,'') FROM audit_log`)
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
		for _, s := range secrets {
			if strings.Contains(row, s) {
				t.Fatalf("audit row leaks %q: %s", s, row)
			}
		}
	}
}
