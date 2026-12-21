package pages

import (
	"go/ast"
	"go/parser"
	"go/token"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#8095: the Settings twin of #7902. An additional till whose main
// till answers operator_proof_required to a session-allowed, shop-wide
// Settings save opens the in-place PIN dialog (proof wording), verifies the
// typed PIN locally (checkStepUp) and only then forwards it as actor_pin.

var stepUpHx = map[string]string{"HX-Request": "true", "HX-Target": "order-type-prompt-msg"}

// stepUpEnv is a main till (switch ON, pinned TLS) and a replica whose
// operators are adm-1 (PIN 7391) and ap-1 (admin, PIN 5522), both also known
// to the main till.
func stepUpEnv(t *testing.T) (*http.ServeMux, *common.Deps, *settingsSyncMain, *bodyRecorder) {
	t.Helper()
	main, rec, plain := pinnedSettingsProofMain(t)
	ap, _ := auth.HashPIN(settingsProofApproverPIN)
	insertTestUserWithPIN(t, main.dp.Db, "ap-1", "ap1", "Approver", "admin", ap)
	mux, dp := newSettingsSyncReplica(t, plain)
	adm, _ := auth.HashPIN(settingsProofAdminPIN)
	insertTestUserWithPIN(t, dp.Db, "adm-1", "adm1", "Admin One", "admin", adm)
	insertTestUserWithPIN(t, dp.Db, "ap-1", "ap1", "Approver", "admin", ap)
	registerInvoices(mux, dp)
	registerEODAPI(mux, dp)
	registerReportRetentionModeAPI(mux, dp, data.NewPOSRepo(dp.Db))
	return mux, dp, main, rec
}

func otForm(pin string) url.Values {
	f := url.Values{"mode": {data.OrderTypePromptModeAtPay}}
	if pin != "" {
		f.Set("override_pin", pin)
	}
	return f
}

const otPath = "/api/settings/order-type-prompt"

func wantSettingsFallback(t *testing.T, rec *httptest.ResponseRecorder, key string) {
	t.Helper()
	if rec.Header().Get("X-UT-Response") == "elevation-prompt" {
		t.Fatalf("got a PIN prompt, want the plain message %s:\n%s", key, rec.Body.String())
	}
	if want := httpx.T("en", key); !strings.Contains(rec.Body.String(), want) && !strings.Contains(rec.Body.String(), html.EscapeString(want)) {
		t.Fatalf("status=%d body=%q, want message %s", rec.Code, rec.Body.String(), key)
	}
}

func TestSettingsStepUp_PromptsThenAppliesWithPIN_8095(t *testing.T) {
	mux, dp, main, rec := stepUpEnv(t)
	r1 := postFormHdr(mux, otPath, otForm(""), &admin1, stepUpHx)
	wantProofPrompt(t, r1, "")
	b := r1.Body.String()
	if !strings.Contains(b, `name="mode" value="at_pay"`) {
		t.Errorf("prompt lacks hidden mode:\n%s", b)
	}
	if strings.Contains(b, `name="override_pin" value=`) || strings.Contains(b, "7391") {
		t.Error("PIN echoed")
	}
	if got := mustSetting(t, dp, data.OrderTypePromptModeKey); got != "" {
		t.Fatalf("written before the PIN: %q", got)
	}

	r2 := postFormHdr(mux, otPath, otForm(settingsProofAdminPIN), &admin1, stepUpHx)
	if r2.Header().Get("X-UT-Response") == "elevation-prompt" || !strings.Contains(r2.Body.String(), "✓") {
		t.Fatalf("retry = %d %q, want saved", r2.Code, r2.Body.String())
	}
	body, wasTLS := rec.last(t)
	if !wasTLS || !strings.Contains(body, `"actor_pin":"7391"`) {
		t.Fatalf("main did not get the PIN over TLS (tls=%v): %s", wasTLS, body)
	}
	if got := mustSetting(t, dp, data.OrderTypePromptModeKey); got != data.OrderTypePromptModeAtPay {
		t.Fatalf("mirror = %q", got)
	}
	if got := mustSetting(t, main.dp, data.OrderTypePromptModeKey); got != data.OrderTypePromptModeAtPay {
		t.Fatalf("main = %q", got)
	}
	assertElevatedSettingsAudit(t, dp, "adm-1")
}

func assertElevatedSettingsAudit(t *testing.T, dp *common.Deps, approver string) {
	t.Helper()
	var n int
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'order_type_prompt_changed' AND actor_id = ? AND blocked_actor_id = 'adm-1'`, approver).Scan(&n); err != nil {
		t.Fatalf("audit query: %v", err)
	}
	if n != 1 {
		t.Fatalf("elevated audit rows with approver %s = %d, want 1", approver, n)
	}
}

func TestSettingsStepUp_WrongPINRepromptsLocally_8095(t *testing.T) {
	mux, _, _, rec := stepUpEnv(t)
	r := postFormHdr(mux, otPath, otForm("1111"), &admin1, stepUpHx)
	wantProofPrompt(t, r, "elevation.error_invalid_pin")
	if !strings.Contains(r.Body.String(), `name="mode" value="at_pay"`) {
		t.Error("re-prompt lost the hidden mode")
	}
	mainSawNothing(t, rec)
}

func TestSettingsStepUp_LockedOut_8095(t *testing.T) {
	mux, _, _, rec := stepUpEnv(t)
	var last *httptest.ResponseRecorder
	for i := 0; i < 8; i++ {
		last = postFormHdr(mux, otPath, otForm("1111"), &admin1, stepUpHx)
		if strings.Contains(last.Body.String(), html.EscapeString(httpx.T("en", "elevation.error_locked_out"))) {
			break
		}
	}
	wantProofPrompt(t, last, "elevation.error_locked_out")
	mainSawNothing(t, rec)
}

func TestSettingsStepUp_OtherManagersPINIsApprover_8095(t *testing.T) {
	mux, dp, _, rec := stepUpEnv(t)
	r := postFormHdr(mux, otPath, otForm(settingsProofApproverPIN), &admin1, stepUpHx)
	if r.Header().Get("X-UT-Response") == "elevation-prompt" || !strings.Contains(r.Body.String(), "✓") {
		t.Fatalf("retry = %d %q", r.Code, r.Body.String())
	}
	body, _ := rec.last(t)
	if !strings.Contains(body, `"approver_id":"ap-1"`) || !strings.Contains(body, `"actor_pin":"5522"`) {
		t.Fatalf("main body lacks approver ap-1: %s", body)
	}
	assertElevatedSettingsAudit(t, dp, "ap-1")
}

func TestSettingsStepUp_CrossOriginRefused_8095(t *testing.T) {
	mux, _, _, rec := stepUpEnv(t)
	h := map[string]string{"HX-Request": "true", "HX-Target": "order-type-prompt-msg", "Sec-Fetch-Site": "cross-site"}
	r := postFormHdr(mux, otPath, otForm(settingsProofAdminPIN), &admin1, h)
	wantProofPrompt(t, r, "elevation.error_unavailable")
	mainSawNothing(t, rec)
}

func TestSettingsStepUp_SwitchOffUnchanged_8095(t *testing.T) {
	mux, dp, main, rec := stepUpEnv(t)
	setSettingsProofFlag(t, main.dp, "false")
	r := postFormHdr(mux, otPath, otForm(""), &admin1, stepUpHx)
	if r.Header().Get("X-UT-Response") == "elevation-prompt" || !strings.Contains(r.Body.String(), "✓") {
		t.Fatalf("save = %d %q", r.Code, r.Body.String())
	}
	if body, _ := rec.last(t); strings.Contains(body, "actor_pin") {
		t.Fatalf("PIN sent with the switch off: %s", body)
	}
	if got := mustSetting(t, dp, data.OrderTypePromptModeKey); got != data.OrderTypePromptModeAtPay {
		t.Fatalf("mirror = %q", got)
	}
}

func TestSettingsStepUp_MainTillNeverPrompts_8095(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	r := postFormHdr(mux, otPath, otForm(""), &admin1, stepUpHx)
	if r.Header().Get("X-UT-Response") == "elevation-prompt" || !strings.Contains(r.Body.String(), "✓") {
		t.Fatalf("main-till save = %d %q", r.Code, r.Body.String())
	}
}

func TestSettingsStepUp_PerTillKeyNeverPrompts_8095(t *testing.T) {
	// printer.* is per-till: it never reaches the main till, so it never
	// asks for operator proof.
	mux, dp, _, _ := stepUpEnv(t)
	registerPrintAPI(mux, dp)
	r := postFormHdr(mux, "/api/settings/printer", url.Values{"mode": {"off"}}, &admin1,
		map[string]string{"HX-Request": "true", "HX-Target": "printer-settings-msg"})
	if r.Header().Get("X-UT-Response") == "elevation-prompt" || r.Code >= 400 {
		t.Fatalf("prompted or failed: %d %s", r.Code, r.Body.String())
	}
}

func TestSettingsStepUp_UnpinnedLinkNoLoop_8095(t *testing.T) {
	// pinnedSettingsProofMain pins the link; drop the pin by pointing the
	// peer at a plain server, as TestSaveShopSettings_UnpinnedTillSendsNoPIN_7905.
	m := newSettingsSyncMain(t)
	setSettingsProofFlag(t, m.dp, "true")
	useProofLimiter(t)
	mux, dp := newSettingsSyncReplica(t, m.srv.URL)
	adm, _ := auth.HashPIN(settingsProofAdminPIN)
	insertTestUserWithPIN(t, dp.Db, "adm-1", "adm1", "Admin One", "admin", adm)
	// A plain-HTTP link is refused before any PIN is asked: no prompt, ever.
	for _, pin := range []string{"", settingsProofAdminPIN} {
		r := postFormHdr(mux, otPath, otForm(pin), &admin1, stepUpHx)
		wantSettingsFallback(t, r, "settings.error.main_till_tls_required")
	}
}

func TestSettingsStepUp_NoPromptWithoutHtmxTarget_8095(t *testing.T) {
	mux, _, _, _ := stepUpEnv(t)
	for name, h := range map[string]map[string]string{
		"no htmx":    nil,
		"no target":  {"HX-Request": "true"},
		"bad target": {"HX-Request": "true", "HX-Target": "a b<script>"},
		// UX M3: only -msg spans are innerHTML sinks; any other target
		// (outerHTML/beforeend cards) gets the plain message.
		"non-msg target": {"HX-Request": "true", "HX-Target": "order-type-card"},
	} {
		r := postFormHdr(mux, otPath, otForm(""), &admin1, h)
		if r.Header().Get("X-UT-Response") == "elevation-prompt" {
			t.Errorf("%s: prompted", name)
		}
		if want := httpx.T("en", "settings.error.main_till_proof_required"); !strings.Contains(r.Body.String(), want) && !strings.Contains(r.Body.String(), html.EscapeString(want)) {
			t.Errorf("%s: body %q lacks the fallback message", name, r.Body.String())
		}
	}
	// multipart
	req := httptest.NewRequest(http.MethodPost, otPath+"?mode=at_pay", strings.NewReader("--b\r\nContent-Disposition: form-data; name=\"mode\"\r\n\r\nat_pay\r\n--b--\r\n"))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=b")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "order-type-prompt-msg")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, auth.WithUser(req, admin1))
	if rec.Header().Get("X-UT-Response") == "elevation-prompt" {
		t.Error("multipart: prompted")
	}
}

func TestSettingsStepUp_UnwiredCallerKeepsMessage_8095(t *testing.T) {
	// A hard-coded allowed check never carries proofWired, so it never prompts.
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, otPath, strings.NewReader("mode=at_pay"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("HX-Request", "true")
	r.Header.Set("HX-Target", "order-type-prompt-msg")
	_ = r.ParseForm()
	main, _, plain := pinnedSettingsProofMain(t)
	_ = main
	_, dp := newSettingsSyncReplica(t, plain)
	err := saveShopSettings(r.Context(), dp, elevationCheck{Outcome: allowed, ActorID: "adm-1"}, map[string]string{common.KeyStoreName: "Corner Shop"})
	if !respondSettingsSyncError(rec, r, err) {
		t.Fatal("not a sync failure")
	}
	wantSettingsFallback(t, rec, "settings.error.main_till_proof_required")
}

func TestSettingsStepUp_EveryWiredHandler_8095(t *testing.T) {
	rows := []struct {
		name, path, target string
		form               url.Values
	}{
		{"order type prompt", otPath, "order-type-prompt-msg", url.Values{"mode": {"at_pay"}}},
		{"invoice seller", "/api/settings/invoice", "invoice-settings-msg", url.Values{"seller_name": {"Corner Shop"}, "seller_address": {"1 High St"}, "seller_vat_no": {"GB123456789"}}},
		{"report retention", "/api/settings/report-retention", "retention-msg", url.Values{"mode": {"till"}}},
		{"eod business day start", "/api/settings/eod", "eod-settings-msg", url.Values{"business_day_start": {"04:00"}}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			mux, _, _, rec := stepUpEnv(t)
			h := map[string]string{"HX-Request": "true", "HX-Target": row.target}
			r1 := postFormHdr(mux, row.path, row.form, &admin1, h)
			wantProofPrompt(t, r1, "")
			if strings.Contains(r1.Body.String(), `name="override_pin" value=`) {
				t.Error("override_pin carried as hidden")
			}
			f := url.Values{}
			for k, v := range row.form {
				f[k] = v
			}
			f.Set("override_pin", settingsProofAdminPIN)
			r2 := postFormHdr(mux, row.path, f, &admin1, h)
			if r2.Header().Get("X-UT-Response") == "elevation-prompt" || r2.Code >= 400 {
				t.Fatalf("retry = %d %q", r2.Code, r2.Body.String())
			}
			if body, _ := rec.last(t); !strings.Contains(body, `"actor_pin":"7391"`) {
				t.Fatalf("main did not get the PIN: %s", body)
			}
		})
	}
}

func TestSettingsStepUp_NeverLogsPIN_8095(t *testing.T) {
	var buf lockedBuffer
	t.Cleanup(logging.CaptureForTest(&buf))
	mux, _, _, _ := stepUpEnv(t)
	var bodies []string
	for _, pin := range []string{"", settingsProofAdminPIN, "246813"} {
		bodies = append(bodies, postFormHdr(mux, otPath, otForm(pin), &admin1, stepUpHx).Body.String())
	}
	bodies = append(bodies, buf.String())
	for _, s := range bodies {
		for _, secret := range []string{settingsProofAdminPIN, "246813", "actor_pin"} {
			if strings.Contains(s, secret) {
				t.Fatalf("%q leaked:\n%s", secret, s)
			}
		}
	}
}

// settingsProofUnwired lists the files whose settings save builds its own
// elevationCheck (no PIN dialog yet; they keep the "make this change on the
// main till" message). Shrink-only: a stale entry fails.
var settingsProofUnwired = map[string]struct {
	n      int
	reason string
}{
	"fiscal_device_page.go":             {2, "full-page form posts with a hard-coded allowed check; follow-up card"},
	"update_api.go":                     {1, "hard-coded allowed check; follow-up card"},
	"menu_layout_settings_page.go":      {2, "own settingsSyncFailure handling (tile show and tile hide write shop.overrides); follow-up card"},
	"customers_sale.go":                 {1, "the cashier quick-add switch posts with a hard-coded allowed check behind customersAction; follow-up card"},
	"import_page.go":                    {2, "currency confirm step uses importCurrencyActor; follow-up card"},
	"staff_page.go":                     {1, "own settingsSyncFailure handling; follow-up card"},
	"receipt_designer.go":               {1, "hard-coded allowed check; follow-up card"},
	"cloud_staff_breakdown_settings.go": {1, "hard-coded allowed check; follow-up card"},
}

// ut-docs#8095 guard: every function that saves through the main till uses
// settingsChangeCheck, never checkOrElevate("settings"), so a new handler
// cannot silently miss the PIN step-up.
func TestSettingsSavePathsUseStepUp_8095(t *testing.T) {
	_, self, _, _ := runtime.Caller(0)
	dir := filepath.Dir(self)
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	fset := token.NewFileSet()
	var bad []string
	unwired := map[string]int{}
	for _, f := range files {
		base := filepath.Base(f)
		if strings.HasSuffix(base, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			var body *ast.BlockStmt
			switch fn := n.(type) {
			case *ast.FuncDecl:
				body = fn.Body
			case *ast.FuncLit:
				body = fn.Body
			}
			if body == nil {
				return true
			}
			saves, check, sites := false, false, 0
			ast.Inspect(body, func(m ast.Node) bool {
				if lit, ok := m.(*ast.FuncLit); ok && lit.Body != body {
					return false // nested literals are judged on their own
				}
				switch c := m.(type) {
				case *ast.CallExpr:
					if id, ok := c.Fun.(*ast.Ident); ok {
						switch id.Name {
						case "saveShopSettings", "saveStateThrough":
							saves = true
						case "checkOrElevate":
							check = true
						case "importCurrencyActor":
							sites++
						}
					}
				case *ast.CompositeLit:
					if id, ok := c.Type.(*ast.Ident); ok && id.Name == "elevationCheck" {
						for _, e := range c.Elts {
							if kv, ok := e.(*ast.KeyValueExpr); ok {
								if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Outcome" {
									sites++ // a hard-coded outcome: no PIN dialog can open
								}
							}
						}
					}
				}
				return true
			})
			if saves && check && base != "settings_stepup.go" {
				bad = append(bad, base+": saves through the main till but gates with checkOrElevate at "+fset.Position(body.Pos()).String())
			}
			if saves && sites > 0 {
				unwired[base] += sites
			}
			return true
		})
	}
	for f, n := range unwired {
		w, ok := settingsProofUnwired[f]
		if !ok || w.n != n {
			bad = append(bad, f+": builds its own elevationCheck on a save path; found "+strconv.Itoa(n)+", allowlisted "+strconv.Itoa(w.n))
		}
	}
	for f := range settingsProofUnwired {
		if _, ok := unwired[f]; !ok {
			bad = append(bad, f+": stale settingsProofUnwired entry (the allowlist only shrinks)")
		}
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		t.Fatalf("settings save paths without the PIN step-up (ut-docs#8095):\n  %s", strings.Join(bad, "\n  "))
	}
}

// UX M1: a form carrying a secret-like field is never written back into the
// dialog's HTML; it gets the plain message instead.
func TestSettingsStepUp_SecretFieldsNeverEchoed_8095(t *testing.T) {
	mux, _, _, _ := stepUpEnv(t)
	f := otForm("")
	f.Set("api_key", "sk-live-123456")
	r := postFormHdr(mux, otPath, f, &admin1, stepUpHx)
	if r.Header().Get("X-UT-Response") == "elevation-prompt" || strings.Contains(r.Body.String(), "sk-live-123456") {
		t.Fatalf("secret field echoed or prompted:\n%s", r.Body.String())
	}
	wantSettingsFallback(t, r, "settings.error.main_till_proof_required")
}

// UX M2: the first prompt and a wrong-PIN re-prompt both carry no summary.
func TestSettingsStepUp_NoSummaryInEitherPrompt_8095(t *testing.T) {
	mux, _, _, _ := stepUpEnv(t)
	for _, pin := range []string{"", "1111"} {
		b := postFormHdr(mux, otPath, otForm(pin), &admin1, stepUpHx).Body.String()
		if strings.Contains(b, "elevation-summary") {
			t.Fatalf("pin=%q: prompt carries a summary:\n%s", pin, b)
		}
	}
}

// Review fix 6: the step-up verifies the local permission the main till will
// check ("settings"), even when the handler's own gate is eod_report. A PIN
// owner who holds eod_report but not settings is refused here, and nothing
// reaches the main till.
func TestSettingsStepUp_VerifiesSettingsActionNotGateAction_8095(t *testing.T) {
	mux, dp, _, rec := stepUpEnv(t)
	if err := data.NewAuthRepo(dp.Db).SetRolePermission(t.Context(), nil, "admin", "settings", false); err != nil {
		t.Fatal(err)
	}
	f := url.Values{"business_day_start": {"04:00"}, "override_pin": {settingsProofAdminPIN}}
	r := postFormHdr(mux, "/api/settings/eod", f, &admin1,
		map[string]string{"HX-Request": "true", "HX-Target": "eod-settings-msg"})
	if strings.Contains(r.Body.String(), "✓") {
		t.Fatalf("saved without the settings permission: %d %s", r.Code, r.Body.String())
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, b := range rec.bodies {
		if strings.Contains(b, "actor_pin") {
			t.Fatalf("PIN reached the main till: %s", b)
		}
	}
}

func TestSettingsSecretField_Words_8095(t *testing.T) {
	for name, want := range map[string]bool{
		"api_key": true, "apiKey": true, "secret_key": true, "secret-key": true, "x.key": true,
		"pin": true, "drawerPin": true, "drawer_pin": true, "password": true, "new_password": true,
		"code": true, "otp": true, "passcode": true, "iban": true, "card_number": true, "authToken": true,
		"key": false, "mode": false, "shipping": false, "mapping": false, "pinned_items": false,
		"keyboard": false, "business_day_start": false, "seller_name": false,
	} {
		if got := settingsSecretField(name); got != want {
			t.Errorf("settingsSecretField(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestSortHidden_StableByNameOnly_8095(t *testing.T) {
	h := []elevationHiddenField{{"b", "2"}, {"a", "z"}, {"b", "1"}, {"a", "y"}}
	sortHidden(h)
	want := []elevationHiddenField{{"a", "z"}, {"a", "y"}, {"b", "2"}, {"b", "1"}}
	for i := range want {
		if h[i] != want[i] {
			t.Fatalf("got %v, want %v", h, want)
		}
	}
}
