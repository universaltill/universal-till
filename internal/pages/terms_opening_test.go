package pages

// ADR-0289, 31 December 2026: the opening page asks a shop that uses the cloud
// service without an acceptance to accept, or to use the till without the cloud.

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/termsnotice"
)

// openingTill is a till that was set up, behind the gate, with these notices
// of the cloud. Every page but the till's own terms pages answers "PAGE".
func openingTill(t *testing.T, ns ...termsnotice.Notice) (http.Handler, *common.Deps) {
	t.Helper()
	_, _, d := newFullAuthDeps(t)
	t.Setenv("UT_AUTH", "on")
	old := termsNoticeNow
	termsNoticeNow = func() time.Time { return time.Date(2025, 3, 2, 9, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { termsNoticeNow = old; termsnotice.Publish(nil, nil) })
	if err := d.Settings.SetMany(t.Context(), map[string]string{
		termsnotice.KeyPulled: termsnotice.EncodePulled(ns, ""), "setup.completed": "true",
	}); err != nil {
		t.Fatal(err)
	}
	publishTermsNotices(t.Context(), d)
	return openingHandler(d), d
}

// openingHandler is a fresh process of the same till: what it remembers of
// the openings is gone.
func openingHandler(d *common.Deps) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("PAGE")) })
	registerTermsNotice(mux, d)
	return registerTermsOpening(mux, d).gate(mux)
}

func openingPost(h http.Handler, path string, f url.Values, u *auth.User) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(f.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("HX-Request", "true")
	return serveGate(h, r, u)
}

func openPage(h http.Handler, path string, u *auth.User) *httptest.ResponseRecorder {
	return serveGate(h, gateReq("GET", path, nil), u)
}

func signForm() url.Values {
	return url.Values{"version": {enroll.TermsVersion}, "dpa_version": {"dpa-v9.9"}, "text": {choiceTextHash(termsTestAsk())}, "accept_terms": {"on"}, "signed_name": {"Sam Example"}, "next": {"/"}}
}

func opensTerms(rec *httptest.ResponseRecorder) bool {
	return rec.Code == http.StatusSeeOther && strings.HasPrefix(rec.Header().Get("Location"), termsSignPath)
}

func auditData(t *testing.T, d *common.Deps, action string) (rows int, details string) {
	t.Helper()
	_ = d.Db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(data_json),'') FROM audit_log WHERE action = ?`, action).Scan(&rows, &details)
	return rows, details
}

func TestOpening_AManagerAnswersBeforeAnythingElse(t *testing.T) {
	h, d := openingTill(t, termsTestAsk())
	for _, p := range []string{"/", "/items", "/import", "/plugin/x", "/", "/name-shop",
		// The window lies over every page (owner, 2 January 2027).
		"/settings", "/settings/staff", "/reports", "/reports/x", "/my-reports", "/journal", "/journal/7", "/orders", "/orders/7", "/open-orders", "/tables",
		"/shifts", "/invoices", "/invoice/7", "/audit", "/fiscal-device", "/fiscal-register", "/channel-orders", "/refund/7", "/backoffice", "/backups/cloud-key",
		// A typed address of a fragment or a download is no way past it.
		"/ui/status", "/ui/fiscal/device/export", "/ext/x/page", "/notifications/", "/api/reports/eod/run"} {
		if rec := openPage(h, p, &mgrUser); !opensTerms(rec) {
			t.Errorf("GET %s = %d %q, want the question", p, rec.Code, rec.Header().Get("Location"))
		}
	}
	if rec := openPage(h, "/terms-notice?id="+termsnotice.AcceptVersion, &mgrUser); !opensTerms(rec) {
		t.Error("the Settings row does not lead to the question")
	}
	// Signing in and out, help, setup and customer pages stay free.
	for _, p := range []string{"/login", "/pin", "/lock", "/logout", "/setup", "/help", "/help/terms-notice", "/public/app.css", "/self-order", "/self-order/x", "/kitchen-display/1", "/healthz", "/report-issue"} {
		if rec := openPage(h, p, &mgrUser); opensTerms(rec) {
			t.Errorf("GET %s leads to the question", p)
		}
	}
	// So does every call a page or the till makes: a payment, a fiscal signature, power, status.
	for _, p := range []string{"/api/pos/x", "/ui/power-panel", "/ui/status", "/ui/fiscal/closing-wait", "/v1/x"} {
		for _, hdr := range []map[string]string{{"HX-Request": "true"}, {"Sec-Fetch-Dest": "empty"}, {"Sec-Fetch-Dest": "", "Accept": "*/*"}} {
			if rec := serveGate(h, gateReq("GET", p, hdr), &mgrUser); opensTerms(rec) || rec.Header().Get("HX-Redirect") != "" {
				t.Errorf("the call GET %s %v leads to the question", p, hdr)
			}
		}
		if rec := openingPost(h, p, url.Values{}, &mgrUser); rec.Code != http.StatusOK || rec.Header().Get("HX-Redirect") != "" {
			t.Errorf("the call POST %s is stopped", p)
		}
	}
	body, en := plainText(openPage(h, termsSignPath, &mgrUser)), readEN(t)
	for _, key := range termsSignTextKeys(termsTestAsk()) {
		if key == "terms.sign.back_to_sale" {
			continue // only beside an open sale
		}
		if want := strings.ReplaceAll(en[key], "%s", isoDay("2025-04-01", "en")); want == "" || !strings.Contains(body, want) {
			t.Errorf("the page lacks %s: %q", key, want)
		}
	}
	for _, want := range []string{"https://universaltill.com/en-gb/legal/merchant-terms/", "https://universaltill.com/en-gb/legal/dpa/", "dpa-v9.9",
		`data-testid="terms-sign-qr-terms"`, `data-testid="terms-sign-qr-dpa"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	form := body[strings.Index(body, `id="terms-sign-form"`):]
	form = form[:strings.Index(form, "</form>")]
	if strings.Contains(form, " checked") {
		t.Error("the box is ticked for the person")
	}
	// The answers stand in one bar: the box, then both, neither pressed for the person.
	for _, want := range []string{`data-testid="terms-sign-bar"`, "terms-sign-tick", "terms-sign-accept", "terms-sign-decline", "terms-sign-undecided"} {
		i := strings.Index(form, want)
		if i < 0 {
			t.Fatalf("the bar lacks %q in this order", want)
		}
		form = form[i:]
	}
	if e := askEntry(t, d); e.ShownAt == "" || e.ChoiceShownAt == "" || e.ChoiceSHA256 != choiceTextHash(termsTestAsk()) {
		t.Errorf("the showing is not recorded: %+v", e)
	}
	if rec := openingPost(h, "/api/terms-notice/later", signForm(), &mgrUser); rec.Header().Get("HX-Redirect") == "/" {
		t.Error("the change notice's Later puts the question off")
	}
	if rec := openPage(openingHandler(d), "/", &mgrUser); !opensTerms(rec) {
		t.Error("the page does not return at the next start")
	}
}

// "I may not decide this" (Legal, part 3): the till opens for this session, the
// press is recorded without an answer, and the named day does not move.
func TestOpening_AManagerWhoMayNotDecideGoesOnAndTheDayStays(t *testing.T) {
	h, d := openingTill(t, termsTestAsk())
	_, cashID := newElevationTestPrincipals(t, d, "mgr-to", "cash-to", "445566")
	cash := auth.User{ID: cashID, Role: "cashier"}
	if openingPost(h, termsSignPathUndecided, signForm(), &mgrUser); askEntry(t, d).UndecidedAt != "" {
		t.Fatal("recorded without the page")
	}
	openPage(h, termsSignPath, &mgrUser)
	if rec := openingPost(h, termsSignPathUndecided, signForm(), &cash); rec.Header().Get("HX-Redirect") == "/" || askEntry(t, d).UndecidedAt != "" {
		t.Error("a cashier pressed it")
	}
	if rec := openingPost(h, termsSignPathUndecided, signForm(), &mgrUser); rec.Header().Get("HX-Redirect") != "/" || openPage(h, "/", &mgrUser).Code != http.StatusOK {
		t.Error("the button does not open the till")
	}
	e := askEntry(t, d)
	if e.UndecidedAt == "" || e.UndecidedRole != "manager" || e.UndecidedSent || e.DeclinedAt != "" || e.AcceptedAt != "" {
		t.Errorf("record = %+v", e)
	}
	if n, details := auditData(t, d, termsnotice.AuditUndecided); n != 1 || !strings.Contains(details, "2025-04-01") {
		t.Errorf("audit = %d %q", n, details)
	}
	if !termsnotice.Waiting() || !opensTerms(openPage(openingHandler(d), "/", &mgrUser)) {
		t.Error("not asked at the next opening")
	}
	// Ten days later: asked again, the same last day, the first press stays.
	termsNoticeNow = func() time.Time { return time.Date(2025, 3, 12, 9, 0, 0, 0, time.UTC) }
	h = openingHandler(d)
	if body := html.UnescapeString(openPage(h, termsSignPath, &mgrUser).Body.String()); !strings.Contains(body, isoDay("2025-04-01", "en")) {
		t.Error("the last day moved")
	}
	openingPost(h, termsSignPathUndecided, signForm(), &mgrUser)
	if n, _ := auditData(t, d, termsnotice.AuditUndecided); n != 2 || askEntry(t, d).UndecidedAt != e.UndecidedAt {
		t.Error("each press is audited, the first one is the record")
	}
}

func TestOpening_AcceptNeedsTheTickAndTheNameAndWorksOffline(t *testing.T) {
	h, d := openingTill(t, termsTestAsk())
	en := readEN(t)
	for field, key := range map[string]string{"accept_terms": msgTermsTickRequired, "signed_name": msgTermsNameRequired} {
		f := signForm()
		f.Del(field)
		if rec := openingPost(h, termsSignPathAccept, f, &mgrUser); !strings.Contains(html.UnescapeString(rec.Body.String()), en[key]) || rec.Header().Get("HX-Redirect") != "" {
			t.Errorf("without %s: %d %s", field, rec.Code, rec.Body)
		}
	}
	f := signForm()
	f.Set("dpa_version", "dpa-v0.1")
	if rec := openingPost(h, termsSignPathAccept, f, &mgrUser); rec.Header().Get("HX-Redirect") != termsSignPath {
		t.Errorf("a page with another agreement: %d %q", rec.Code, rec.Header().Get("HX-Redirect"))
	}
	for _, text := range []string{"", strings.Repeat("0", 64)} {
		f = signForm()
		f.Set("text", text)
		if rec := openingPost(h, termsSignPathAccept, f, &mgrUser); rec.Header().Get("HX-Redirect") != termsSignPath {
			t.Errorf("accepted the text %q: %d %s", text, rec.Code, rec.Body)
		}
	}
	if nset(t, d, "marketplace.terms_version") != "" || askEntry(t, d).AcceptedAt != "" {
		t.Fatal("recorded a refused press")
	}
	if rec := openingPost(h, termsSignPathAccept, signForm(), &mgrUser); !signedView(rec, "/") {
		t.Fatalf("accepting = %d %s", rec.Code, rec.Body)
	}
	e := askEntry(t, d)
	if e.AcceptedBy != "m1" || e.AcceptedRole != "manager" || e.AcceptedDPA != "dpa-v9.9" || e.AcceptedText != choiceTextHash(termsTestAsk()) || e.AcceptedSent || nset(t, d, enroll.KeyTermsSignedName) != "Sam Example" {
		t.Errorf("record = %+v, name %q", e, nset(t, d, enroll.KeyTermsSignedName))
	}
	if _, _, _, ok := enroll.AcceptedTerms(t.Context(), d.Settings); !ok {
		t.Error("Settings and the registration do not know the acceptance")
	}
	if n, details := auditData(t, d, termsnotice.AuditAccepted); n != 1 || strings.Contains(details, "Sam Example") {
		t.Errorf("audit = %d %q; want one row without the typed name", n, details)
	}
	if rec := openPage(openingHandler(d), "/", &mgrUser); rec.Code != http.StatusOK {
		t.Error("asked again after the answer")
	}
}

func TestOpening_UseTheTillWithoutTheCloudIsAnAnswer(t *testing.T) {
	h, d := openingTill(t, termsTestAsk())
	if openingPost(h, termsSignPathDecline, signForm(), &mgrUser); askEntry(t, d).DeclinedAt != "" {
		t.Fatal("an answer without the page")
	}
	openPage(h, termsSignPath, &mgrUser)
	f := url.Values{"version": {enroll.TermsVersion}, "dpa_version": {"dpa-v9.9"}, "text": {choiceTextHash(termsTestAsk())}, "next": {"/items"}}
	if rec := openingPost(h, termsSignPathDecline, f, &mgrUser); rec.Header().Get("HX-Redirect") != "/items" {
		t.Fatalf("answer = %d %s", rec.Code, rec.Body)
	}
	e := askEntry(t, d)
	if e.DeclinedAt == "" || e.DeclinedBy != "m1" || e.DeclinedRole != "manager" || e.DeclinedSent || e.AcceptedAt != "" {
		t.Errorf("record = %+v", e)
	}
	if n, details := auditData(t, d, termsnotice.AuditDeclined); n != 1 || !strings.Contains(details, choiceTextHash(termsTestAsk())) || !strings.Contains(details, "2025-04-01") {
		t.Errorf("audit = %d %q", n, details)
	}
	if termsnotice.Waiting() || opensTerms(openPage(openingHandler(d), "/", &mgrUser)) {
		t.Error("asked again after the answer")
	}
	if body := html.UnescapeString(openPage(h, "/terms-notice", &mgrUser).Body.String()); !strings.Contains(body, readEN(t)["terms.sign.without_accept"]) {
		t.Error("the page does not say how to accept later")
	}
	// Nothing of the till itself changed.
	if enroll.Stopped(t.Context(), d.Settings) {
		t.Error("the till stopped its contact by itself")
	}
}

func TestOpening_ACashierReadsOneLineAndSellsOn(t *testing.T) {
	h, d := openingTill(t, termsTestAsk())
	if rec := openPage(h, "/", &cashUser); rec.Code != http.StatusOK {
		t.Fatalf("a cashier is stopped: %d", rec.Code)
	}
	if rec := openPage(h, termsSignPath, &cashUser); rec.Code != http.StatusForbidden {
		t.Errorf("a cashier opens the question: %d", rec.Code)
	}
	line := func(u *auth.User) bool {
		return cashierTermsLine(auth.WithUser(gateReq("GET", "/", nil), *u), d)
	}
	if !line(&cashUser) || line(&mgrUser) {
		t.Error("the line is for the cashier alone")
	}
	_ = d.Settings.Set(t.Context(), "display.mode", "self_order")
	if line(&cashUser) {
		t.Error("customers read the line")
	}
	_ = d.Settings.Set(t.Context(), "display.mode", "")
	openPage(h, termsSignPath, &mgrUser)
	mgrID, cashID := newElevationTestPrincipals(t, d, "mgr-to", "cash-to", "445566")
	cash := auth.User{ID: cashID, Role: "cashier"}
	f := signForm()
	if rec := openingPost(h, termsSignPathDecline, f, &cash); !strings.Contains(rec.Body.String(), termsSignPathDecline) || askEntry(t, d).DeclinedAt != "" {
		t.Fatalf("a cashier must get the PIN prompt: %s", rec.Body)
	}
	f.Set("override_pin", "445566")
	openingPost(h, termsSignPathAccept, f, &cash)
	if got := askEntry(t, d).AcceptedBy; got != mgrID {
		t.Errorf("accepted_by = %q, want the approver %q", got, mgrID)
	}
	if line(&cashUser) {
		t.Error("the line stays after the answer")
	}
}

func TestOpening_ASaleIsNeverInterrupted(t *testing.T) {
	h, d := openingTill(t, termsTestAsk())
	if rec := openingPost(h, "/api/pos/scan", url.Values{"code": {"tea"}}, &mgrUser); rec.Code != http.StatusOK {
		t.Errorf("a sale was stopped: %d", rec.Code)
	}
	d.Engine.AddLineWithModifiers(pos.BasketLine{SKU: "tea", Name: "Tea", PriceCents: 250}, 1, nil)
	if rec := openPage(h, "/", &mgrUser); rec.Code != http.StatusOK {
		t.Errorf("interrupted an open basket: %d", rec.Code)
	}
	// What finishes or parks it is open; the rest of the till is not (owner, 2 January 2027).
	for _, p := range []string{"/", "/open-orders", "/tables", "/shifts", "/plugin/pay"} {
		if rec := openPage(h, p, &mgrUser); rec.Code != http.StatusOK {
			t.Errorf("GET %s is closed while a sale is open: %d", p, rec.Code)
		}
	}
	for _, p := range []string{"/settings", "/reports", "/items", "/orders/7", "/journal", "/customers", "/ui/sync-chip"} {
		if rec := openPage(h, p, &mgrUser); !opensTerms(rec) {
			t.Errorf("GET %s is open beside a sale: %d", p, rec.Code)
		}
	}
	// The window never lies over the sale itself, and leads back to it.
	if rec := openPage(h, termsSignPath+"?next=/", &mgrUser); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Errorf("the window lies over an open sale: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if body := openPage(h, termsSignPath+"?next=/settings", &mgrUser).Body.String(); !strings.Contains(body, `href="/" hx-boost="false" data-testid="terms-sign-back-to-sale"`) {
		t.Error("no way back to the open sale")
	}
	if got := pollFrom(h, "/settings", &mgrUser); got != "" {
		t.Errorf("an open page is called away during a sale: %q", got)
	}
	if got := pollFrom(h, "/", &mgrUser); got != "" {
		t.Errorf("the sale screen is called away from a sale: %q", got)
	}
	d.Engine = pos.NewServiceWithResolver(pos.Config{}, stubResolver{}) // paid
	if body := openPage(h, termsSignPath+"?next=/settings", &mgrUser).Body.String(); strings.Contains(body, "terms-sign-back-to-sale") {
		t.Error("a way out without an answer")
	}
	if got := pollFrom(h, "/", &mgrUser); got != "ut:terms-ask" {
		t.Errorf("the open sale screen does not hear that the question waits: %q", got)
	}
	if rec := openPage(h, "/", &mgrUser); !opensTerms(rec) {
		t.Error("the sale is finished and the window does not come")
	}
}

func TestOpening_AFailedReadOrABrokenRecordNeverLocksTheTill(t *testing.T) {
	h, d := openingTill(t, termsTestAsk())
	_ = d.Settings.Set(t.Context(), termsnotice.KeyState, "{broken")
	if rec := openPage(h, "/", &mgrUser); !opensTerms(rec) {
		t.Error("a broken record is no answer")
	}
	openPage(h, termsSignPath, &mgrUser)
	if rec := openingPost(h, termsSignPathAccept, signForm(), &mgrUser); !signedView(rec, "/") {
		t.Errorf("a broken record stops the answer: %d %s", rec.Code, rec.Body)
	}
	h, d = openingTill(t, termsTestAsk())
	_ = d.Settings.Set(t.Context(), termsnotice.KeyPulled, "{broken")
	if rec := openPage(h, "/", &mgrUser); rec.Code != http.StatusOK {
		t.Error("a broken question locks the till")
	}
	h, d = openingTill(t, termsTestAsk())
	if _, err := d.Db.Exec(`ALTER TABLE settings RENAME TO settings_gone`); err != nil {
		t.Fatal(err)
	}
	rec := openPage(h, "/", &mgrUser)
	if _, err := d.Db.Exec(`ALTER TABLE settings_gone RENAME TO settings`); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("a failed read locks the till: %d", rec.Code)
	}
	if rec := openPage(openingHandler(d), "/", &mgrUser); !opensTerms(rec) {
		t.Error("not asked at the next opening")
	}
}

func TestOpening_WhoIsNotAsked(t *testing.T) {
	// The cloud does not ask: a shop that accepted, one that does not use the
	// cloud service, a till that never reached it, and the switch off.
	h, _ := openingTill(t)
	if rec := openPage(h, "/", &mgrUser); rec.Code != http.StatusOK {
		t.Error("a till the cloud does not ask")
	}
	// A change notice keeps its own page with "Later".
	change := termsTestAsk()
	change.Kind, change.AcceptRequired = termsnotice.KindNotice, false
	h, _ = openingTill(t, change)
	if rec := openPage(h, "/", &mgrUser); rec.Code != http.StatusOK {
		t.Error("a change notice became a forced page")
	}
	h, d := openingTill(t, termsTestAsk())
	d.Cfg.Demo = true
	if rec := openPage(h, "/", &mgrUser); rec.Code != http.StatusOK {
		t.Error("the demo asks")
	}
	h, _ = openingTill(t, termsTestAsk())
	if rec := openPage(h, "/", nil); rec.Code != http.StatusOK {
		t.Error("a request without a session is the sign-in's, not the gate's")
	}
	h, d = openingTill(t, termsTestAsk())
	_ = d.Settings.Set(t.Context(), "display.mode", "self_order")
	if rec := openPage(h, "/", &mgrUser); rec.Code != http.StatusOK {
		t.Error("the customers' page asks")
	}
	if rec := openPage(h, "/items", &mgrUser); !opensTerms(rec) {
		t.Error("a manager on a self-order till is not asked")
	}
	for _, p := range []string{termsSignPathAccept, termsSignPathDecline, termsSignPathUndecided} {
		if !demoDeniedRoutes["POST "+p] {
			t.Errorf("the demo takes %s", p)
		}
	}
}

func TestSetupWizard_BothAnswersToTheTerms(t *testing.T) {
	form := func(answer string) url.Values {
		return url.Values{"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Test Shop"}, "till_name": {"Till 1"}, "city": {"Leeds"},
			"terms_answer": {answer}, "accept_terms": {"on"}, "signed_name": {"Sam Example"}, "dpa_version": {enroll.DPAVersion}}
	}
	mux, svc, d := newFullAuthDeps(t)
	body := getAs(mux, "/setup?lang=en", nil).Body.String()
	for _, want := range []string{`data-step="11"`, `value="` + enroll.DPAVersion + `"`, `data-testid="setup-terms-without"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the wizard lacks %s", want)
		}
	}
	for _, field := range []string{"accept_terms", "signed_name", "dpa_version"} {
		f := form(termsAnswerAccept)
		f.Del(field)
		if rec := postForm(mux, "/api/setup", f, nil); rec.Code != http.StatusOK {
			t.Errorf("accepted without %s: %d", field, rec.Code)
		}
	}
	if first, _ := svc.NeedsFirstBoot(t.Context()); !first || nset(t, d, "setup.completed") == "true" {
		t.Fatal("a refused finish saved something")
	}
	if rec := postForm(mux, "/api/setup", form(termsAnswerAccept), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("finish = %d", rec.Code)
	}
	if _, _, _, ok := enroll.AcceptedTerms(t.Context(), d.Settings); !ok || nset(t, d, enroll.KeyTermsSignedName) != "Sam Example" {
		t.Error("the wizard did not store the acceptance")
	}

	mux, _, d = newFullAuthDeps(t)
	if rec := postForm(mux, "/api/setup", form(termsAnswerWithout), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("finish without the cloud = %d", rec.Code)
	}
	if n, _ := auditData(t, d, termsnotice.AuditDeclined); n != 1 || nset(t, d, "marketplace.terms_version") != "" || nset(t, d, enroll.KeyTermsSignedName) != "" {
		t.Errorf("the other answer: %d audit rows, version %q", n, nset(t, d, "marketplace.terms_version"))
	}
}

// The record cannot be WRITTEN (disk full, a trigger): can a manager still reach the sale screen?
func TestOpening_AFailedWriteNeverLocksTheTill(t *testing.T) {
	h, d := openingTill(t, termsTestAsk())
	for _, op := range []string{"INSERT", "UPDATE"} {
		if _, err := d.Db.Exec(`CREATE TRIGGER red_` + op + ` BEFORE ` + op + ` ON settings BEGIN SELECT RAISE(ABORT,'disk full'); END`); err != nil {
			t.Fatal(err)
		}
	}
	if rec := openPage(h, termsSignPath, &mgrUser); rec.Code != http.StatusSeeOther {
		t.Errorf("a page whose answer cannot be stored is shown: %d", rec.Code)
	}
	if rec := openPage(h, "/", &mgrUser); rec.Code != http.StatusOK {
		t.Errorf("a manager cannot open the sale screen: %d %s", rec.Code, rec.Header().Get("Location"))
	}
}

// A till with an old acceptance that never reached the cloud: the manager declines. What does the till still hold and send?
func TestOpening_DeclineClearsTheOldAcceptance(t *testing.T) {
	h, d := openingTill(t, termsTestAsk())
	_ = enroll.RecordTermsAcceptance(t.Context(), d.Settings, "en")
	openPage(h, termsSignPath, &mgrUser)
	openingPost(h, termsSignPathDecline, signForm(), &mgrUser)
	_, _, _, ok := enroll.AcceptedTerms(t.Context(), d.Settings)
	if askEntry(t, d).DeclinedAt == "" {
		t.Fatal("not declined")
	}
	if ok {
		t.Error("after 'without the cloud' the old acceptance is still stored; the next registration sends it and Settings says accepted")
	}
}

// The disk fills up while the page is open: the press fails, the till opens.
func TestOpening_AFailedAnswerLetsTheTillOpen(t *testing.T) {
	for _, path := range []string{termsSignPathAccept, termsSignPathDecline, termsSignPathUndecided} {
		h, d := openingTill(t, termsTestAsk())
		openPage(h, termsSignPath, &mgrUser)
		for _, op := range []string{"INSERT", "UPDATE"} {
			if _, err := d.Db.Exec(`CREATE TRIGGER full_` + op + ` BEFORE ` + op + ` ON settings BEGIN SELECT RAISE(ABORT,'disk full'); END`); err != nil {
				t.Fatal(err)
			}
		}
		openingPost(h, path, signForm(), &mgrUser)
		if rec := openPage(h, "/", &mgrUser); rec.Code != http.StatusOK {
			t.Errorf("%s: a manager cannot open the sale screen: %d", path, rec.Code)
		}
	}
}

// ADR-0289 decision 36: the cloud side of this shop is locked. The till says so,
// and what accepting brings back, on the page and in Settings.
func TestOpening_ALockedShopReadsHowToUnlock(t *testing.T) {
	n := termsTestAsk()
	n.ChoiceDay, n.Locked = "2025-02-20", true
	h, d := openingTill(t, n)
	en := readEN(t)
	title := "Cloud service locked: accept the terms to unlock"
	rec := openPage(h, termsSignPath, &mgrUser)
	body, day := plainText(rec), isoDay("2025-02-20", "en")
	for _, want := range []string{title, "nobody accepted our terms by the end of " + day + ", UK time", "This till sells as usual and keeps its data", "Between 30 and 65 days after " + day + " we delete",
		"starts again by itself", "the owner starts it again", "To leave instead"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, key := range []string{"terms.sign.by_day", "terms.sign.after_day"} {
		if old := strings.ReplaceAll(en[key], "%s", isoDay("2025-02-20", "en")); strings.Contains(body, old) {
			t.Errorf("the page still says %q", old)
		}
	}
	f := signForm()
	f.Set("text", choiceTextHash(n))
	if rec := openingPost(h, "/api/terms-sign", f, &mgrUser); !signedView(rec, "/") || termsNoticeSettingsRow(t.Context(), d, true) != nil {
		t.Error("accepting does not settle it")
	}
}

var tagRe = regexp.MustCompile(`</?(bdi|strong|span)[^>]*>`)

// plainText is the page without the marks around a date.
func plainText(rec *httptest.ResponseRecorder) string {
	return html.UnescapeString(tagRe.ReplaceAllString(rec.Body.String(), ""))
}

// Legal, lock-read.md question 1: "at once" is said only when the cloud says
// that it stops by itself. A till that was told nothing says "at once or within
// 14 days at the latest", which is true both ways.
func TestOpening_AtOnceOnlyWhenTheCloudSaysSo(t *testing.T) {
	en := readEN(t)
	soon, now := en["terms.sign.without_text"], en["terms.sign.without_text_now"]
	if !strings.HasPrefix(soon, "Then we end the cloud service for this shop, at once or within 14 days at the latest: sync,") ||
		!strings.HasPrefix(now, "Then the cloud service for this shop stops at once: sync,") || !strings.Contains(now, "You can still download your data on my.universaltill.com.") ||
		!strings.HasSuffix(soon, "every feature of the till itself.") || !strings.HasSuffix(now, "every feature of the till itself.") {
		t.Fatalf("not the approved words: %q / %q", soon, now)
	}
	ask := func(on bool) termsnotice.Notice { n := termsTestAsk(); n.StopOn = on; return n }
	for _, on := range []bool{false, true} {
		n := ask(on)
		h, d := openingTill(t, n)
		body := plainText(openPage(h, termsSignPath, &mgrUser))
		want, not := soon, now
		if on {
			want, not = now, soon
		}
		if !strings.Contains(body, want) || strings.Contains(body, not) {
			t.Errorf("stop on %v: the wrong sentence", on)
		}
		if e := askEntry(t, d); e.ChoiceSHA256 != choiceTextHash(ask(on)) || choiceTextHash(ask(on)) == choiceTextHash(ask(!on)) {
			t.Errorf("stop on %v: the record names another text", on)
		}
		form := signForm()
		form.Set("text", choiceTextHash(ask(!on)))
		if rec := openingPost(h, "/api/terms-sign/without-cloud", form, &mgrUser); rec.Header().Get("HX-Redirect") != termsSignPath || askEntry(t, d).DeclinedAt != "" {
			t.Errorf("stop on %v: an answer to the other sentence counts", on)
		}
		form.Set("text", choiceTextHash(ask(on)))
		rec := openingPost(h, "/api/terms-sign/without-cloud", form, &auth.User{ID: "c1", Role: "cashier"})
		summary := en["elevation.summary.terms_without"]
		if on {
			summary = "Use the till without the cloud: the cloud service for this shop stops now"
		}
		if !strings.Contains(html.UnescapeString(rec.Body.String()), summary+"<") {
			t.Errorf("stop on %v: the PIN prompt does not say %q", on, summary)
		}
	}
}

// T-3, and only when it is true: the cloud said that it stops by itself, or
// that the plan has ended.
func TestADeclinedShopReadsThatItsCloudServiceIsOff(t *testing.T) {
	const off = "The cloud service for this shop is off. This till sells as usual. You can accept at any time; the cloud service then starts again."
	declined := termsnotice.Entry{Version: termsnotice.AcceptVersion, DeclinedAt: "2025-03-02T10:00:00Z"}
	for _, c := range []struct {
		stopOn bool
		status string
		want   bool
	}{{false, "", false}, {true, "", true}, {false, "lapsed", true}, {false, "active", false}} {
		d := mustDeps(t)
		n := termsTestAsk()
		n.StopOn = c.stopOn
		pulled := []termsnotice.Notice{n}
		if c.status != "" {
			pulled = nil // the cloud asks no more once it has the answer
		}
		if err := d.Settings.SetMany(t.Context(), map[string]string{
			termsnotice.KeyPulled: termsnotice.EncodePulled(pulled, ""), entitlement.KeySubscriptionStatus: c.status,
			termsnotice.KeyState: termsnotice.State{termsnotice.AcceptVersion: declined}.Encode(""),
		}); err != nil {
			t.Fatal(err)
		}
		v := termsView(t.Context(), d, "en")
		if v["declinedDay"] != httpx.FormatDate(time.Date(2025, 3, 2, 10, 0, 0, 0, time.UTC).Local(), "en") || v["cloudOff"] != c.want {
			t.Errorf("%+v: %v %v", c, v["declinedDay"], v["cloudOff"])
		}
		if got := readEN(t)["terms.sign.without_off"]; got != off {
			t.Errorf("not the approved words: %q", got)
		}
	}
}
