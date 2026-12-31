package pages

// ADR-0289: the terms change notice on the till. The binding rules: it never
// blocks a sale, a cashier sees no page, the press records who, when and
// which version, and nothing is shown in the demo.

import (
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/notify"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/termsnotice"
)

func termsTestNotice() termsnotice.Notice {
	n, err := termsnotice.Clean(termsnotice.Notice{
		ID: "dpa-v9.9", Document: termsnotice.DocDPA, Version: "dpa-v9.9", Kind: termsnotice.KindNotice, EffectiveDate: "2025-03-01",
		URL: "https://universaltill.com/en-gb/legal/dpa/",
		Texts: map[string]termsnotice.Text{termsnotice.FallbackLang: {
			Title: "Our agreement has a new version",
			Body:  "It applies from {applies_from}.\n\n- First change <b>bold</b>\n- Second change\n\nYou may end the terms until {last_day}.",
		}},
	})
	if err != nil {
		panic(err)
	}
	return n
}

// termsMux is a till that holds one pulled notice nobody has read.
func termsMux(t *testing.T, ns ...termsnotice.Notice) (*http.ServeMux, *common.Deps) {
	t.Helper()
	_, _, d := newFullAuthDeps(t)
	t.Setenv("UT_AUTH", "on")
	if len(ns) == 0 {
		ns = []termsnotice.Notice{termsTestNotice()}
	}
	if err := d.Settings.SetMany(t.Context(), map[string]string{
		termsnotice.KeyPulled: termsnotice.EncodePulled(ns, ""), "setup.completed": "true",
	}); err != nil {
		t.Fatal(err)
	}
	orig := termsNoticeNow
	termsNoticeNow = func() time.Time { return time.Date(2025, 3, 2, 9, 0, 0, 0, time.UTC) }
	publishTermsNotices(t.Context(), d)
	t.Cleanup(func() {
		termsNoticeNow = orig
		termsnotice.Publish(nil, nil)
	})
	mux := http.NewServeMux()
	registerTermsNotice(mux, d)
	return mux, d
}

// termsShown is the record after one showing of the page; termsLater after
// one "Later" on a page that was shown.
func termsShown(st termsnotice.State, n termsnotice.Notice, now time.Time) termsnotice.State {
	out, _ := termsnotice.Shown(st, n, termsnotice.ShownInput{Now: now, By: "m1", Role: "manager"})
	return out
}

func termsLater(st termsnotice.State, n termsnotice.Notice, now time.Time) termsnotice.State {
	out, _ := termsnotice.Later(termsShown(st, n, now), n, now)
	return out
}

func termsState(t *testing.T, d *common.Deps) termsnotice.Entry {
	t.Helper()
	return termsnotice.ParseState(nset(t, d, termsnotice.KeyState), "")["dpa-v9.9"]
}

func TestTermsNoticePage_CashierRefusedManagerSeesTextDatesLinkAndQR(t *testing.T) {
	mux, d := termsMux(t)
	if rec := getAs(mux, "/terms-notice", &cashUser); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier GET = %d, want 403", rec.Code)
	}
	if termsState(t, d).ShownAt != "" {
		t.Fatal("a cashier's visit counted as telling the shop")
	}
	rec := getAs(mux, "/terms-notice", &mgrUser)
	if rec.Code != http.StatusOK {
		t.Fatalf("manager GET = %d: %s", rec.Code, rec.Body.String())
	}
	raw := rec.Body.String()
	body := html.UnescapeString(raw)
	en := readEN(t)
	for _, want := range []string{
		"Our agreement has a new version", "Second change",
		en["terms.notice.applies_from"], en["terms.notice.told_on"], en["terms.notice.last_day"], en["terms.notice.end_how"],
		en["terms.notice.confirm"], en["terms.notice.later"], en["terms.notice.effect"],
		"https://universaltill.com/en-gb/legal/dpa/", `data-testid="terms-notice-qr"`, "data:image/png;base64,",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// Our text is plain text: markup in it is escaped, never rendered.
	if strings.Contains(raw, "<b>bold</b>") {
		t.Error("markup inside a notice text was rendered")
	}
	// The tokens are filled with this shop's own dates: told on 2 March,
	// so the last day is 1 April.
	if strings.Contains(body, "{applies_from}") || strings.Contains(body, "{last_day}") {
		t.Error("a token was left in the text")
	}
	if e := termsState(t, d); e.ShownAt != "2025-03-02T09:00:00Z" || e.ReadAt != "" || e.LastPromptAt != "" {
		t.Errorf("after a plain visit: %+v; want shown at the first rendering, not read, not a prompt", e)
	}
	content := raw[strings.Index(raw, `data-testid="terms-notice"`):]
	// The shared layout after the page (its own dialogs) is not this page.
	if end := strings.Index(content, `data-testid="terms-notice-end"`); end > 0 {
		content = content[:end]
	} else {
		t.Fatal("the page has no end marker")
	}
	for _, bad := range []string{"showModal", "<dialog", "autofocus"} {
		if strings.Contains(content, bad) {
			t.Errorf("page contains %q: the notice must never be a modal", bad)
		}
	}
}

func TestTermsNoticeRead_RecordsWhoWhenWhichVersionOnce(t *testing.T) {
	mux, d := termsMux(t)
	getAs(mux, "/terms-notice", &mgrUser)
	form := url.Values{"id": {"dpa-v9.9"}, "version": {"dpa-v9.9"}, "next": {"/reports"}, "prompt": {"true"}}
	rec := postForm(mux, "/api/terms-notice/read", form, &mgrUser)
	if rec.Code != http.StatusOK || rec.Header().Get("HX-Redirect") != "/reports" {
		t.Fatalf("read = %d redirect=%q: %s", rec.Code, rec.Header().Get("HX-Redirect"), rec.Body.String())
	}
	e := termsState(t, d)
	if e.ReadAt != "2025-03-02T09:00:00Z" || e.ReadBy != "m1" || e.Version != "dpa-v9.9" || e.Role != "manager" || e.Locale != "en-gb" {
		t.Errorf("receipt = %+v", e)
	}
	if termsnotice.Waiting() {
		t.Error("the status line must go once the notice is read")
	}
	var n int
	if err := d.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = ?`, termsnotice.AuditRead).Scan(&n); err != nil || n != 1 {
		t.Errorf("audit rows = %d (%v), want 1", n, err)
	}
	// A second press changes nothing and audits nothing.
	other := auth.User{ID: "m2", Role: "manager"}
	postForm(mux, "/api/terms-notice/read", form, &other)
	if e2 := termsState(t, d); e2.ReadBy != "m1" || e2.ReadAt != e.ReadAt {
		t.Errorf("second press changed the receipt: %+v", e2)
	}
	_ = d.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = ?`, termsnotice.AuditRead).Scan(&n)
	if n != 1 {
		t.Errorf("audit rows after a second press = %d, want 1", n)
	}
	// The page now says it was read and offers no button.
	body := getAs(mux, "/terms-notice", &mgrUser).Body.String()
	if !strings.Contains(body, `data-testid="terms-notice-done"`) || strings.Contains(body, `data-testid="terms-notice-read"`) {
		t.Error("a read notice must show the done line and no button")
	}
}

func TestTermsNoticeRead_StalePageRefusedAndCashierNeedsAManagerPIN(t *testing.T) {
	mux, d := termsMux(t)
	getAs(mux, "/terms-notice", &mgrUser)
	stale := url.Values{"id": {"dpa-v9.9"}, "version": {"dpa-v9.8"}}
	if rec := postForm(mux, "/api/terms-notice/read", stale, &mgrUser); rec.Code != http.StatusBadRequest {
		t.Errorf("another version = %d, want 400", rec.Code)
	}
	if rec := postForm(mux, "/api/terms-notice/read", url.Values{"id": {"nope"}, "version": {"nope"}}, &mgrUser); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown notice = %d, want 400", rec.Code)
	}
	mgrID, cashID := newElevationTestPrincipals(t, d, "mgr-tn", "cash-tn", "445566")
	cash := auth.User{ID: cashID, Role: "cashier"}
	form := url.Values{"id": {"dpa-v9.9"}, "version": {"dpa-v9.9"}}
	rec := postForm(mux, "/api/terms-notice/read", form, &cash)
	if rec.Header().Get("X-UT-Response") != "elevation-prompt" && !strings.Contains(rec.Body.String(), "override_pin") {
		t.Fatalf("a cashier must get the PIN prompt: %d %s", rec.Code, rec.Body.String())
	}
	if termsState(t, d).ReadAt != "" {
		t.Fatal("no PIN: receipt stored")
	}
	form.Set("override_pin", "445566")
	if rec := postForm(mux, "/api/terms-notice/read", form, &cash); rec.Code != http.StatusOK {
		t.Fatalf("valid PIN = %d: %s", rec.Code, rec.Body.String())
	}
	if got := termsState(t, d).ReadBy; got != mgrID {
		t.Errorf("read_by = %q, want the approver %q", got, mgrID)
	}
}

func TestTermsNoticeLater_CountsAndNeverRecordsAReading(t *testing.T) {
	mux, d := termsMux(t)
	getAs(mux, "/terms-notice", &mgrUser)
	form := url.Values{"id": {"dpa-v9.9"}, "next": {"/reports"}}
	if rec := postForm(mux, "/api/terms-notice/later", form, &cashUser); rec.Code != http.StatusForbidden {
		t.Errorf("cashier Later = %d, want 403", rec.Code)
	}
	rec := postForm(mux, "/api/terms-notice/later", form, &mgrUser)
	if rec.Code != http.StatusOK || rec.Header().Get("HX-Redirect") != "/reports" {
		t.Fatalf("later = %d redirect=%q", rec.Code, rec.Header().Get("HX-Redirect"))
	}
	if e := termsState(t, d); e.LaterCount != 1 || e.ReadAt != "" || e.ShownAt == "" {
		t.Errorf("after Later: %+v", e)
	}
	if !termsnotice.Waiting() {
		t.Error("Later must keep the status line")
	}
}

func termsGateFixture(t *testing.T) (http.Handler, *common.Deps) {
	t.Helper()
	_, d := termsMux(t)
	stub := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("PAGE")) })
	return termsNoticeGate(stub, d), d
}

func TestTermsNoticeGate_ManagerOncePerSessionNeverOverASale(t *testing.T) {
	h, _ := termsGateFixture(t)
	rec := serveGate(h, gateReq("GET", "/settings", nil), &mgrUser)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/terms-notice?prompt=1&id=dpa-v9.9&next=%2Fsettings" {
		t.Fatalf("code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := serveGate(h, gateReq("GET", "/reports", nil), &mgrUser); rec.Code != http.StatusOK {
		t.Errorf("second navigation in the session = %d, want no redirect", rec.Code)
	}
	for _, p := range []string{"/", "/tables", "/orders", "/open-orders", "/shifts", "/refund/1", "/journal/1", "/journal", "/channel-orders", "/channel-orders/7", "/self-order/x", "/api/pos/x", "/ui/anything", "/kitchen-display/1", "/help/x", "/terms-notice", "/notice-read"} {
		fresh, _ := termsGateFixture(t)
		if rec := serveGate(fresh, gateReq("GET", p, nil), &mgrUser); rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d: the gate must never act there (sale, refund, cash-up, customer pages, APIs)", p, rec.Code)
		}
	}
}

func TestTermsNoticeGate_NotForCashierAnonymousOrDemo(t *testing.T) {
	h, _ := termsGateFixture(t)
	if rec := serveGate(h, gateReq("GET", "/settings", nil), &cashUser); rec.Code != http.StatusOK {
		t.Errorf("cashier = %d", rec.Code)
	}
	if rec := serveGate(h, gateReq("GET", "/settings", nil), nil); rec.Code != http.StatusOK {
		t.Errorf("anonymous = %d", rec.Code)
	}
	dm, dd := termsGateFixture(t)
	demoDeps(t, dd)
	if rec := serveGate(dm, gateReq("GET", "/settings", nil), &mgrUser); rec.Code != http.StatusOK {
		t.Errorf("demo = %d", rec.Code)
	}
}

// An open basket: the manager who steps into Settings mid-sale is let
// through. The notice waits until the basket is empty.
func TestTermsNoticeGate_NotWhileABasketIsOpen(t *testing.T) {
	h, d := termsGateFixture(t)
	if d.Engine == nil {
		t.Skip("this fixture has no sale engine")
	}
	d.Engine.AddLineWithModifiers(pos.BasketLine{SKU: "tea", Name: "Tea", PriceCents: 250}, 1, nil)
	if len(d.Engine.Lines()) == 0 {
		t.Fatal("the basket line was not added")
	}
	if rec := serveGate(h, gateReq("GET", "/settings", nil), &mgrUser); rec.Code != http.StatusOK {
		t.Fatalf("with an open basket the gate redirected: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestTermsNoticeGate_SilentWithoutANoticeAfterReadingAndAfterThreeLaters(t *testing.T) {
	h, d := termsGateFixture(t)
	n := termsTestNotice()
	st := termsnotice.State{}
	for i := 0; i < 3; i++ {
		st = termsLater(st, n, time.Date(2025, 2, 20, 9, 0, 0, 0, time.UTC))
	}
	_ = d.Settings.Set(t.Context(), termsnotice.KeyState, st.Encode(""))
	if rec := serveGate(h, gateReq("GET", "/settings", nil), &mgrUser); rec.Code != http.StatusOK {
		t.Errorf("after three times Later the page still opened by itself: %d", rec.Code)
	}
	h2, d2 := termsGateFixture(t)
	st2, _ := termsnotice.MarkRead(termsShown(termsnotice.State{}, n, time.Now()), n, termsnotice.ReadInput{Now: time.Now(), By: "m1"})
	_ = d2.Settings.Set(t.Context(), termsnotice.KeyState, st2.Encode(""))
	publishTermsNotices(t.Context(), d2)
	if rec := serveGate(h2, gateReq("GET", "/settings", nil), &mgrUser); rec.Code != http.StatusOK {
		t.Errorf("a read notice still redirected: %d", rec.Code)
	}
	h3, d3 := termsGateFixture(t)
	_ = d3.Settings.Set(t.Context(), termsnotice.KeyPulled, "")
	publishTermsNotices(t.Context(), d3)
	if rec := serveGate(h3, gateReq("GET", "/settings", nil), &mgrUser); rec.Code != http.StatusOK {
		t.Errorf("no notice at all still redirected: %d", rec.Code)
	}
}

// Read on another till or on my.: the cloud says so and this till is quiet.
func TestTermsNotice_ReadElsewhereShowsNoButtonAndNoPrompt(t *testing.T) {
	n := termsTestNotice()
	n.ToldAt, n.ReadAt, n.LastDay = "2025-03-01T08:00:00Z", "2025-03-01T08:05:00Z", "2025-03-31"
	mux, d := termsMux(t, n)
	if termsnotice.Waiting() {
		t.Error("a notice the shop already read must not raise the status line")
	}
	body := getAs(mux, "/terms-notice", &mgrUser).Body.String()
	if !strings.Contains(body, `data-testid="terms-notice-done"`) || strings.Contains(body, `data-testid="terms-notice-read"`) {
		t.Error("read elsewhere: want the done line and no button")
	}
	if termsState(t, d).ShownAt != "" {
		t.Error("showing a notice that was already read must not write a new record")
	}
}

func TestTermsNoticeRoutesAreDeniedInTheDemo(t *testing.T) {
	for _, p := range []string{"GET /terms-notice", "POST /api/terms-notice/read", "POST /api/terms-notice/later"} {
		if !demoDeniedRoutes[p] || demoAllowedRoutes[p] {
			t.Errorf("%q must be denied in the demo", p)
		}
	}
}

// ADR-0193 decision 11: an event notice goes to the notification centre,
// never onto the status bar as a new chip. A manager gets one row that opens
// the notice; a cashier (no "settings" action) gets none; the row cannot be
// dismissed and goes when the notice is read.
func TestTermsNotice_CentreRowForManagersOnlyUntilRead(t *testing.T) {
	r := newNotifRig(t, true)
	ctx := t.Context()
	n := termsTestNotice()
	if err := r.dp.Settings.SetMany(ctx, map[string]string{termsnotice.KeyPulled: termsnotice.EncodePulled([]termsnotice.Notice{n}, "")}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { termsnotice.Publish(nil, nil) })
	publishTermsNotices(ctx, r.dp)
	rows := r.rows(t)
	if len(rows) != 1 || rows[0].Kind != notify.KindTermsNotice || rows[0].Key != "dpa-v9.9" || rows[0].Target != "terms.notice" {
		t.Fatalf("rows = %+v, want one terms.notice row for dpa-v9.9", rows)
	}
	if href, ok := notify.Href(rows[0].Target, rows[0].TargetParams); !ok || href != "/terms-notice" {
		t.Errorf("the row opens %q (%v), want /terms-notice", href, ok)
	}
	cashier, err := r.svc.List(ctx, notify.Viewer{Allowed: []string{notify.ViewPermission}}, notify.Inbox)
	if err != nil || len(cashier) != 0 {
		t.Errorf("a cashier sees %d rows (%v), want none", len(cashier), err)
	}
	if err := r.svc.Dismiss(ctx, rows[0].ID); err == nil {
		t.Error("the row was dismissed: it must stay until the notice is read")
	}
	gen := notify.Generation()
	publishTermsNotices(ctx, r.dp)
	if len(r.rows(t)) != 1 || notify.Generation() != gen {
		t.Error("the same state again must leave one row and write nothing")
	}
	st, _ := termsnotice.MarkRead(termsShown(termsnotice.State{}, n, time.Now()), n, termsnotice.ReadInput{Now: time.Now(), By: "m1"})
	_ = r.dp.Settings.Set(ctx, termsnotice.KeyState, st.Encode(""))
	publishTermsNotices(ctx, r.dp)
	if rows := r.rows(t); len(rows) != 0 {
		t.Errorf("after reading: %+v, want no row", rows)
	}
	// Centre off (its default): nothing is raised; the gate still prompts.
	notify.SetCenterOn(false)
	_ = r.dp.Settings.Set(ctx, termsnotice.KeyState, "")
	publishTermsNotices(ctx, r.dp)
	notify.SetCenterOn(true)
	if rows := r.rows(t); len(rows) != 0 {
		t.Errorf("centre off: %+v, want no row", rows)
	}
}

// No new status-bar chip (the footer-chip guard): the layout names no terms
// notice item.
func TestStatusBarHasNoTermsNoticeChip(t *testing.T) {
	if raw := readRepoFile(t, "web/ui/layouts/base.html"); strings.Contains(raw, "terms-notice") || strings.Contains(raw, "termsnoticewaiting") {
		t.Error("the status bar must not carry a terms notice chip (ADR-0193 decision 11)")
	}
}

// ---- legal second read, 2026-12-25 ----

// Mechanism 3: a plain first showing is recorded with what was shown and to
// whom, and writes one audit row with the local user. A second visit, also by
// another manager, writes nothing more.
func TestTermsNoticePage_FirstShowingIsRecordedAndAuditedOnce(t *testing.T) {
	mux, d := termsMux(t)
	getAs(mux, "/terms-notice", &mgrUser)
	e := termsState(t, d)
	n := termsTestNotice()
	if e.ShownBy != "m1" || e.ShownRole != "manager" || e.ShownLocale != "en-gb" || e.ShownAppVersion == "" ||
		e.TextSHA256 != termsnotice.TextHash(n.Texts[termsnotice.FallbackLang]) || e.FromBuild {
		t.Errorf("first showing = %+v", e)
	}
	var actor, payload string
	if err := d.Db.QueryRow(`SELECT actor_id, COALESCE(data_json, '') FROM audit_log WHERE action = ?`, termsnotice.AuditShown).Scan(&actor, &payload); err != nil {
		t.Fatalf("no audit row for the first showing: %v", err)
	}
	if actor != "m1" || !strings.Contains(payload, "dpa-v9.9") || !strings.Contains(payload, e.TextSHA256) {
		t.Errorf("audit actor %q payload %s", actor, payload)
	}
	other := auth.User{ID: "m2", Role: "manager"}
	getAs(mux, "/terms-notice", &other)
	if got := auditActions(t, d, termsnotice.AuditShown); got != 1 {
		t.Errorf("audit rows for showing = %d, want 1", got)
	}
	if e2 := termsState(t, d); e2.ShownBy != "m1" || e2.ShownAt != e.ShownAt {
		t.Errorf("a second showing rewrote the first: %+v", e2)
	}
}

// Notice text changes 2 and 8, mechanism 4: the labels, the line under the
// dates and the line above the buttons.
func TestTermsNoticePage_SaysThatTheDatesDoNotDependOnTheButton(t *testing.T) {
	mux, _ := termsMux(t)
	body := html.UnescapeString(getAs(mux, "/terms-notice", &mgrUser).Body.String())
	for _, want := range []string{
		"Published on", "Applies in full to your shop after",
		"The dates above do not depend on which button you press.",
		"The version applies, and the dates run, whether or not it is pressed.",
		"name your shop",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// Until the cloud has confirmed the day, the page says the dates are
	// counted on this till and can only move later.
	// The line must not promise "only later": another till or my. may have
	// shown the notice earlier, and this till's clock may run ahead.
	if !strings.Contains(body, "These dates are counted on this till and are not final. They are confirmed when the till next reaches our cloud. If your shop was shown this notice earlier on another till or on my.universaltill.com, the dates count from that earlier day.") ||
		strings.Contains(body, "only be later") {
		t.Error("the provisional line must be the approved wording of the legal re-read")
	}
	if !strings.Contains(body, `data-testid="terms-notice-provisional"`) {
		t.Error("a day the cloud has not confirmed must be named as provisional")
	}
	n := termsTestNotice()
	n.ToldAt, n.LastDay = "2025-03-01T08:00:00Z", "2025-03-31"
	mux2, _ := termsMux(t, n)
	if body := getAs(mux2, "/terms-notice", &mgrUser).Body.String(); strings.Contains(body, `data-testid="terms-notice-provisional"`) {
		t.Error("a day the cloud confirmed is not provisional")
	}
}

// Mechanism 4: a fixed row at the top of Settings while a notice is unread,
// whether or not the notification centre is on, also after three times
// "Later". It goes when the notice is read.
func TestSettingsShowsAFixedRowUntilTheNoticeIsRead(t *testing.T) {
	full, _, d := newFullAuthDeps(t)
	t.Setenv("UT_AUTH", "on")
	n := termsTestNotice()
	st := termsnotice.State{}
	for i := 0; i < 3; i++ {
		st = termsLater(st, n, time.Date(2025, 2, 20, 9, 0, 0, 0, time.UTC))
	}
	_ = d.Settings.SetMany(t.Context(), map[string]string{
		termsnotice.KeyPulled: termsnotice.EncodePulled([]termsnotice.Notice{n}, ""), termsnotice.KeyState: st.Encode(""), "setup.completed": "true",
	})
	t.Cleanup(func() { termsnotice.Publish(nil, nil) })
	publishTermsNotices(t.Context(), d)
	if notify.CenterOn() {
		t.Fatal("this test needs the notification centre off (its default)")
	}
	body := getAs(full, "/settings", &mgrUser).Body.String()
	i := strings.Index(body, `data-testid="settings-terms-notice"`)
	if i < 0 {
		t.Fatal("Settings has no terms notice row while a notice is unread")
	}
	if row := body[i:]; !strings.Contains(row[:strings.Index(row, "</div>")], `href="/terms-notice?id=dpa-v9.9"`) {
		t.Error("the row must link to the notice")
	}
	read, _ := termsnotice.MarkRead(st, n, termsnotice.ReadInput{Now: time.Now(), By: "m1"})
	_ = d.Settings.Set(t.Context(), termsnotice.KeyState, read.Encode(""))
	publishTermsNotices(t.Context(), d)
	if body := getAs(full, "/settings", &mgrUser).Body.String(); strings.Contains(body, `data-testid="settings-terms-notice"`) {
		t.Error("the row must go once the notice is read")
	}
}

// ---- code review, 2026-12-25 ----

// M3: a press or a "Later" posted without the page ever being rendered is
// refused and stores nothing: the shop was not told.
func TestTermsNotice_PressAndLaterAreRefusedWithoutAShowing(t *testing.T) {
	mux, d := termsMux(t)
	form := url.Values{"id": {"dpa-v9.9"}, "version": {"dpa-v9.9"}, "next": {"/reports"}}
	for _, p := range []string{"/api/terms-notice/read", "/api/terms-notice/later"} {
		if rec := postForm(mux, p, form, &mgrUser); rec.Code != http.StatusBadRequest {
			t.Errorf("POST %s before a showing = %d, want 400", p, rec.Code)
		}
	}
	if raw := nset(t, d, termsnotice.KeyState); raw != "" {
		t.Errorf("a refused post stored %s", raw)
	}
	for _, a := range []string{termsnotice.AuditRead, termsnotice.AuditPostponed} {
		if got := auditActions(t, d, a); got != 0 {
			t.Errorf("a refused post wrote %d audit rows %q", got, a)
		}
	}
}

// The other half of the busy rule: a card payment can be pending although
// the basket shows no line.
func TestTermsNoticeGate_NotWhileATenderIsPending(t *testing.T) {
	h, d := termsGateFixture(t)
	termsPendingTender(t, d)
	if rec := serveGate(h, gateReq("GET", "/settings", nil), &mgrUser); rec.Code != http.StatusOK {
		t.Fatalf("with a pending tender the gate redirected: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

// termsPendingTender leaves a card payment without an answer on the engine,
// with no line in the basket.
func termsPendingTender(t *testing.T, d *common.Deps) {
	t.Helper()
	if d.Engine == nil {
		t.Fatal("this fixture has no sale engine")
	}
	d.Engine.LockTender("sig", pos.PendingTender{Unknown: []pos.UnknownLeg{{MethodID: "demopay", RequestID: "r1"}}})
	if len(d.Engine.Lines()) != 0 || !d.Engine.HasPendingTender() {
		t.Fatal("setup: want a pending tender and an empty basket")
	}
}

// termsSignIn is a till with a real sign-in, one unread notice and nothing
// being sold. PINs: manager 4321, cashier 1234.
func termsSignIn(t *testing.T) (*common.Deps, http.Handler) {
	t.Helper()
	dp, _, h := kioskLoginHarness(t)
	t.Setenv("UT_AUTH", "on")
	if err := dp.Settings.SetMany(t.Context(), map[string]string{
		termsnotice.KeyPulled: termsnotice.EncodePulled([]termsnotice.Notice{termsTestNotice()}, ""), "setup.completed": "true",
	}); err != nil {
		t.Fatal(err)
	}
	publishTermsNotices(t.Context(), dp)
	t.Cleanup(func() { termsnotice.Publish(nil, nil) })
	return dp, h
}

const termsSignInDest = "/terms-notice?prompt=1&id=dpa-v9.9&next=%2F"

// D1: a shop that only sells never opens an admin page. Right after a manager
// signs in, with nothing being sold, the till opens the notice, once a day,
// then goes on to the sale screen.
func TestTermsNoticeAfterSignIn_ManagerOnceADay(t *testing.T) {
	dp, h := termsSignIn(t)
	if got := kioskPostLogin(h, "4321", "", nil).Header().Get("Location"); got != termsSignInDest {
		t.Fatalf("a manager signs in: %q, want %q", got, termsSignInDest)
	}
	// The page was rendered (that is what stores the day), so a second
	// sign-in on the same day goes straight to the sale screen.
	n := termsTestNotice()
	st, _ := termsnotice.Shown(termsnotice.State{}, n, termsnotice.ShownInput{Now: time.Now(), Prompt: true})
	_ = dp.Settings.Set(t.Context(), termsnotice.KeyState, st.Encode(""))
	if got := kioskPostLogin(h, "4321", "", nil).Header().Get("Location"); got != "/" {
		t.Errorf("the second sign-in of the day: %q, want /", got)
	}
	st, _ = termsnotice.Shown(termsnotice.State{}, n, termsnotice.ShownInput{Now: time.Now().Add(-24 * time.Hour), Prompt: true})
	_ = dp.Settings.Set(t.Context(), termsnotice.KeyState, st.Encode(""))
	if got := kioskPostLogin(h, "4321", "", nil).Header().Get("Location"); got != termsSignInDest {
		t.Errorf("the next day: %q, want the notice again", got)
	}
	// The same "Later" rules: after three times it no longer opens by itself.
	yesterday := time.Now().Add(-24 * time.Hour)
	for i := 0; i < 3; i++ {
		st = termsLater(st, n, yesterday)
	}
	_ = dp.Settings.Set(t.Context(), termsnotice.KeyState, st.Encode(""))
	if got := kioskPostLogin(h, "4321", "", nil).Header().Get("Location"); got != "/" {
		t.Errorf("after three times Later: %q, want /", got)
	}
}

func TestTermsNoticeAfterSignIn_NeverForACashierASaleDemoOrKiosk(t *testing.T) {
	for name, tc := range map[string]struct {
		pin, next string
		setup     func(*common.Deps)
	}{
		"a cashier": {"1234", "", func(*common.Deps) {}},
		"an open basket": {"4321", "", func(d *common.Deps) {
			d.Engine.AddLineWithModifiers(pos.BasketLine{SKU: "tea", Name: "Tea", PriceCents: 250}, 1, nil)
		}},
		"a pending tender": {"4321", "", func(d *common.Deps) { termsPendingTender(t, d) }},
		"the demo":         {"4321", "", func(d *common.Deps) { demoDeps(t, d) }},
		"setup not done":   {"4321", "", func(d *common.Deps) { _ = d.Settings.Set(t.Context(), "setup.completed", "") }},
		"a kiosk":          {"4321", "", func(d *common.Deps) { _ = d.Settings.Set(t.Context(), "display.mode", "self_order") }},
		"leaving a kiosk":  {"4321", "kiosk", func(d *common.Deps) { _ = d.Settings.Set(t.Context(), "display.mode", "self_order") }},
		"nothing waits":    {"4321", "", func(*common.Deps) { termsnotice.Publish(nil, nil) }},
	} {
		dp, h := termsSignIn(t)
		tc.setup(dp)
		if rec := kioskPostLogin(h, tc.pin, tc.next, nil); rec.Code != http.StatusSeeOther || strings.Contains(rec.Header().Get("Location"), "terms-notice") {
			t.Errorf("%s: %d %q; the notice must not open", name, rec.Code, rec.Header().Get("Location"))
		}
	}
}

// The notice after a sign-in goes back to the sale screen, and no other admin
// prompt (shop name, notice read) comes in front of it.
func TestTermsNoticePage_ReturnsToTheSaleScreenAndIsNoAdminPageForTheOtherGates(t *testing.T) {
	if got := safeTermsNoticeNext("/"); got != "/" {
		t.Errorf("next=/ becomes %q", got)
	}
	if nameShopGateCandidate(gateReq("GET", "/terms-notice?prompt=1&id=x&next=%2F", nil)) {
		t.Error("another prompt would open in front of the notice")
	}
	mux, _ := termsMux(t)
	getAs(mux, "/terms-notice?prompt=1&next=%2F", &mgrUser)
	rec := postForm(mux, "/api/terms-notice/later", url.Values{"id": {"dpa-v9.9"}, "next": {"/"}}, &mgrUser)
	if rec.Header().Get("HX-Redirect") != "/" {
		t.Errorf("Later goes to %q, want /", rec.Header().Get("HX-Redirect"))
	}
}

// The gates that share the exemption list never act on selling and order work.
func TestNameShopGate_ExemptsOnlineOrdersAndTheJournal(t *testing.T) {
	for _, p := range []string{"/channel-orders", "/channel-orders/7", "/journal"} {
		if nameShopGateCandidate(gateReq("GET", p, nil)) {
			t.Errorf("GET %s can be redirected; want it exempt", p)
		}
	}
}

// A day the cloud confirmed in its answer to the receipt is not provisional.
func TestTermsNoticePage_TheReceiptsAnswerEndsTheProvisionalLine(t *testing.T) {
	mux, d := termsMux(t)
	getAs(mux, "/terms-notice", &mgrUser)
	st := termsnotice.WithAnswer(termsnotice.ParseState(nset(t, d, termsnotice.KeyState), ""), "dpa-v9.9", "2025-03-01T08:00:00Z", "")
	_ = d.Settings.Set(t.Context(), termsnotice.KeyState, st.Encode(""))
	if body := getAs(mux, "/terms-notice", &mgrUser).Body.String(); strings.Contains(body, `data-testid="terms-notice-provisional"`) {
		t.Error("the cloud's answer to the receipt must end the provisional line")
	}
}

// ---- second review, 2026-12-25 ----

// Medium 1: "busy" is what every other busy check says (tillSaleBlocker): a
// resumed order with only "add by hand" lines has no priced line and is
// still a live order, and so is an order on the other engines.
func TestTermsNotice_NeverOverAnyLiveOrder(t *testing.T) {
	byHand := pos.BasketSnapshot{AddByHand: []pos.ByHandLine{{Name: "Latte", Qty: 2}}}
	for name, setup := range map[string]func(*common.Deps){
		"a resumed order with only add-by-hand lines": func(d *common.Deps) { d.Engine.RestoreHeld(byHand, pos.HeldOrigin{ID: "h1"}) },
		"an order on this till's self-order engine": func(d *common.Deps) {
			d.KioskEngine = pos.NewServiceWithResolver(pos.Config{}, nil)
			d.KioskEngine.RestoreHeld(byHand, pos.HeldOrigin{ID: "h2"})
		},
		"a payment running": func(d *common.Deps) {
			if !d.Engine.TryBeginTender() {
				t.Fatal("setup: the tender did not start")
			}
		},
		"a basket edit running": func(d *common.Deps) {
			if !d.Engine.BeginBasketEdit() {
				t.Fatal("setup: the edit did not start")
			}
		},
		"a shift being closed": func(*common.Deps) {
			shiftCloseInFlight.Add(1)
			t.Cleanup(func() { shiftCloseInFlight.Add(-1) })
		},
	} {
		t.Run(name, func(t *testing.T) {
			dp, h := termsSignIn(t)
			setup(dp)
			if got := kioskPostLogin(h, "4321", "", nil).Header().Get("Location"); strings.Contains(got, "terms-notice") {
				t.Errorf("sign-in opened the notice: %q", got)
			}
			g := termsNoticeGate(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }), dp)
			if rec := serveGate(g, gateReq("GET", "/settings", nil), &mgrUser); rec.Code != http.StatusOK {
				t.Errorf("the admin gate opened the notice: %d %q", rec.Code, rec.Header().Get("Location"))
			}
		})
	}
}

// Medium 2: what this till showed for one shop is no showing for another.
func TestTermsNotice_AnotherShopsRecordIsNeverUsed(t *testing.T) {
	mux, d := termsMux(t)
	if d.Cfg == nil {
		d.Cfg = &config.Config{}
	}
	set := func(id string) { d.Cfg.Marketplace.StoreID = id }
	set("shop-a")
	form := url.Values{"id": {"dpa-v9.9"}, "version": {"dpa-v9.9"}, "next": {"/reports"}}
	getAs(mux, "/terms-notice", &mgrUser)
	if rec := postForm(mux, "/api/terms-notice/read", form, &mgrUser); rec.Code != http.StatusOK {
		t.Fatalf("setup: read = %d", rec.Code)
	}
	if ns, st := loadTermsNotices(t.Context(), d); len(termsnotice.Open(ns, st)) != 0 {
		t.Fatal("setup: shop A has read the notice")
	}
	set("shop-b")
	if _, st := loadTermsNotices(t.Context(), d); len(st) != 0 {
		t.Errorf("shop B uses shop A's record: %+v", st)
	}
	if rec := postForm(mux, "/api/terms-notice/read", form, &mgrUser); rec.Code == http.StatusOK {
		t.Error("shop B: a press without a showing at shop B was accepted")
	}
}

// The printed day and the last day are the same clock's days (UK), wherever
// the till stands: 9:00 on 10 January in Sydney is 9 January in the UK.
func TestTermsNoticePage_TheToldDayAndTheLastDayAreBothUKDays(t *testing.T) {
	syd, err := time.LoadLocation("Australia/Sydney")
	if err != nil {
		t.Fatal(err)
	}
	local := time.Local
	time.Local = syd
	t.Cleanup(func() { time.Local = local })
	told := time.Date(2025, 1, 10, 9, 0, 0, 0, syd)
	v := termsNoticeView(termsTestNotice(), termsnotice.Entry{ShownAt: told.UTC().Format(time.RFC3339)}, "en-GB", told)
	if v["toldOn"] != isoDay("2025-01-09", "en-GB") || v["lastDay"] != isoDay("2025-02-08", "en-GB") {
		t.Errorf("told on %v, last day %v; want 9 January and 8 February (30 days)", v["toldOn"], v["lastDay"])
	}
}
