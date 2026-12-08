package pages

import (
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/noticeread"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

// ut-docs#7716 (epic #7714): the "notice read" screen. Binding rules from the
// legal record: it never blocks, never over a sale, never for a cashier; the
// tick acts on its own; the buttons never write the sharing state.

func noticeMux(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	_, _, d := newFullAuthDeps(t)
	t.Setenv("UT_AUTH", "on")
	mux := http.NewServeMux()
	registerNoticeRead(mux, d)
	return mux, d
}

func nset(t *testing.T, d *common.Deps, k string) string {
	t.Helper()
	v, _, _ := d.Settings.Get(t.Context(), k)
	return v
}

func confirmForm(extra url.Values) url.Values {
	f := url.Values{"checkin_version": {"checkin-notice-v4"}, "details_version": {"shop-details-notice-v1"}, "surface": {"update_prompt"}}
	for k, v := range extra {
		f[k] = v
	}
	return f
}

func TestNoticeReadPage_CashierRefusedManagerSeesTheNinePartsAndItMarksShown(t *testing.T) {
	mux, d := noticeMux(t)
	if rec := getAs(mux, "/notice-read", &cashUser); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier GET = %d, want 403", rec.Code)
	}
	if enroll.NoticeShownCurrent(t.Context(), d.Settings) {
		t.Fatal("a cashier's visit marked the notice shown")
	}
	rec := getAs(mux, "/notice-read", &mgrUser)
	if rec.Code != http.StatusOK {
		t.Fatalf("manager GET = %d: %s", rec.Code, rec.Body.String())
	}
	body := html.UnescapeString(rec.Body.String())
	en := readEN(t)
	for _, k := range []string{"notice.read.title", "notice.read.lead", "notice.read.sent_heading", "notice.read.sent", "notice.read.why_heading",
		"notice.read.why", "notice.read.never_heading", "notice.read.never", "notice.read.stop_heading", "notice.read.stop_v2",
		"notice.read.choice_heading", "notice.read.full_heading", "notice.read.effect", "notice.read.receipt", "notice.read.confirm",
		"notice.read.later", "notice.read.later_hint", "notice.read.no_details", "notice.read.edit_details",
		"registration.notice.v4.receipt", "registration.notice.v3.controller", "registration.notice.v3.body",
		"setup.details.share_label", "setup.details.share_notice", "setup.details.share_stop"} {
		if !strings.Contains(body, en[k]) {
			t.Errorf("page lacks %s: %q", k, en[k])
		}
	}
	content := body[strings.Index(body, `class="notice-read"`):]
	content = content[:strings.Index(content, `data-testid="notice-read-actions"`)]
	for _, bad := range []string{"showModal", "<dialog"} {
		if strings.Contains(content, bad) {
			t.Errorf("page contains %q: the screen must never be a modal", bad)
		}
	}
	if !enroll.NoticeShownCurrent(t.Context(), d.Settings) || nset(t, d, enroll.KeyNoticeVersion) != "checkin-notice-v4" {
		t.Error("rendering to a manager must mark checkin-notice-v4 shown")
	}
	if got := nset(t, d, noticeread.KeyShownCount); got != "" && got != "0" {
		t.Errorf("shown_count = %q after a plain visit (no ?prompt=1), want unchanged", got)
	}
	getAs(mux, "/notice-read?prompt=1&next=%2Freports", &mgrUser)
	if got := nset(t, d, noticeread.KeyShownCount); got != "1" {
		t.Errorf("shown_count = %q after ?prompt=1, want 1", got)
	}
}

func TestNoticeReadPage_NextIsLocalOnly(t *testing.T) {
	cases := map[string]string{
		"/reports": "/reports", "": "/settings#settings-privacy", "//evil.example": "/settings#settings-privacy",
		"https://evil.example": "/settings#settings-privacy", "/notice-read": "/settings#settings-privacy",
		"/name-shop": "/settings#settings-privacy", "/a\\b": "/settings#settings-privacy",
	}
	for in, want := range cases {
		if got := safeNoticeReadNext(in); got != want {
			t.Errorf("safeNoticeReadNext(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNoticeReadConfirm_StoresTheReceiptAndNeverTouchesSharing(t *testing.T) {
	mux, d := noticeMux(t)
	ctx := t.Context()
	_ = d.Settings.SetMany(ctx, map[string]string{shopdetails.KeySharing: "off", shopdetails.KeyNoticeVersion: "shop-details-notice-v1", shopdetails.KeyChangedAt: "x"})
	before := []string{nset(t, d, shopdetails.KeySharing), nset(t, d, shopdetails.KeyNoticeVersion), nset(t, d, shopdetails.KeyChangedAt)}
	rec := postForm(mux, "/api/notice-read/confirm", confirmForm(url.Values{"next": {"/reports"}}), &mgrUser)
	if rec.Code != http.StatusOK || rec.Header().Get("HX-Redirect") != "/reports" {
		t.Fatalf("confirm = %d redirect=%q: %s", rec.Code, rec.Header().Get("HX-Redirect"), rec.Body.String())
	}
	for k, want := range map[string]string{
		noticeread.KeyReadCheckinVersion: "checkin-notice-v4", noticeread.KeyReadDetailsVersion: "shop-details-notice-v1",
		noticeread.KeyReadScreenVersion: "notice-read-v1", noticeread.KeyReadSurface: "update_prompt",
		noticeread.KeyReadBy: "m1", noticeread.KeyReadLocale: "en",
	} {
		if got := nset(t, d, k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	first := nset(t, d, noticeread.KeyReadAt)
	if _, err := time.Parse(time.RFC3339, first); err != nil {
		t.Fatalf("read_at = %q", first)
	}
	if !enroll.NoticeShownCurrent(ctx, d.Settings) {
		t.Error("confirm must leave v4 shown")
	}
	payload := lastAuditPayload(t, d, "notice_read")
	for _, want := range []string{"checkin-notice-v4", "shop-details-notice-v1", "update_prompt"} {
		if !strings.Contains(payload, want) {
			t.Errorf("audit payload %s lacks %q", payload, want)
		}
	}
	if strings.Contains(payload, "m1") {
		t.Errorf("audit payload carries free text or an id: %s", payload)
	}
	// second press keeps the first read_at
	time.Sleep(1100 * time.Millisecond)
	postForm(mux, "/api/notice-read/confirm", confirmForm(nil), &mgrUser)
	if got := nset(t, d, noticeread.KeyReadAt); got != first {
		t.Errorf("second press moved read_at to %q, want the first %q", got, first)
	}
	after := []string{nset(t, d, shopdetails.KeySharing), nset(t, d, shopdetails.KeyNoticeVersion), nset(t, d, shopdetails.KeyChangedAt)}
	if strings.Join(before, "|") != strings.Join(after, "|") {
		t.Errorf("the button wrote the sharing state: %v -> %v", before, after)
	}
}

func TestNoticeReadConfirm_StalePageRefused(t *testing.T) {
	mux, d := noticeMux(t)
	rec := postForm(mux, "/api/notice-read/confirm", confirmForm(url.Values{"checkin_version": {"checkin-notice-v3"}}), &mgrUser)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("stale confirm = %d, want 400", rec.Code)
	}
	if nset(t, d, noticeread.KeyReadAt) != "" {
		t.Error("a stale page stored a receipt")
	}
}

func TestNoticeReadConfirm_ElevationAndWrongPIN(t *testing.T) {
	mux, d := noticeMux(t)
	mgrID, cashID := newElevationTestPrincipals(t, d, "mgr-nr", "cash-nr", "445566")
	cash := auth.User{ID: cashID, Role: "cashier"}
	rec := postForm(mux, "/api/notice-read/confirm", confirmForm(nil), &cash)
	if rec.Header().Get("X-UT-Response") != "elevation-prompt" && !strings.Contains(rec.Body.String(), "override_pin") {
		t.Fatalf("a session without the grant must get the PIN prompt: %d %s", rec.Code, rec.Body.String())
	}
	if nset(t, d, noticeread.KeyReadAt) != "" {
		t.Fatal("no PIN: receipt stored")
	}
	postForm(mux, "/api/notice-read/confirm", confirmForm(url.Values{"override_pin": {"000000"}}), &cash)
	if nset(t, d, noticeread.KeyReadAt) != "" {
		t.Fatal("wrong PIN: receipt stored")
	}
	rec = postForm(mux, "/api/notice-read/confirm", confirmForm(url.Values{"override_pin": {"445566"}}), &cash)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid PIN = %d: %s", rec.Code, rec.Body.String())
	}
	if got := nset(t, d, noticeread.KeyReadBy); got != mgrID {
		t.Errorf("read_by = %q, want the approver %q", got, mgrID)
	}
}

func TestNoticeReadLater_Schedule(t *testing.T) {
	mux, d := noticeMux(t)
	untilIn := func(want time.Duration) {
		t.Helper()
		got, err := time.Parse(time.RFC3339, nset(t, d, noticeread.KeyPostponedUntil))
		if err != nil {
			t.Fatalf("postponed_until = %q", nset(t, d, noticeread.KeyPostponedUntil))
		}
		if diff := time.Until(got) - want; diff > time.Minute || diff < -time.Minute {
			t.Errorf("postponed_until in %v, want about %v", time.Until(got), want)
		}
	}
	for i, want := range []time.Duration{24 * time.Hour, 7 * 24 * time.Hour} {
		rec := postForm(mux, "/api/notice-read/later", url.Values{"next": {"/reports"}}, &mgrUser)
		if rec.Code != http.StatusOK || rec.Header().Get("HX-Redirect") != "/reports" {
			t.Fatalf("later #%d = %d redirect=%q", i+1, rec.Code, rec.Header().Get("HX-Redirect"))
		}
		untilIn(want)
	}
	postForm(mux, "/api/notice-read/later", url.Values{}, &mgrUser)
	if nset(t, d, noticeread.KeyPostponedUntil) != "" || nset(t, d, noticeread.KeyPostponedCount) != "3" {
		t.Errorf("after the 3rd: until=%q count=%q, want empty / 3", nset(t, d, noticeread.KeyPostponedUntil), nset(t, d, noticeread.KeyPostponedCount))
	}
	if dec := noticeread.Due(noticeread.Load(t.Context(), d.Settings), time.Now().Add(1000*24*time.Hour), noticeread.Flags{Manager: true, Main: true}); dec.Prompt {
		t.Error("a full prompt after the 3rd postponement")
	}
	if nset(t, d, shopdetails.KeySharing) != "" {
		t.Error("'Remind me later' wrote the sharing state")
	}
}

// ---- the tick ----

func sharingPost(mux *http.ServeMux, share string, u *auth.User, extra url.Values) *httptest.ResponseRecorder {
	f := url.Values{"share": {share}}
	for k, v := range extra {
		f[k] = v
	}
	return postForm(mux, "/api/notice-read/sharing", f, u)
}

func TestTick_UntickWithNoDetailsIsStored(t *testing.T) {
	mux, d := noticeMux(t)
	rec := sharingPost(mux, "off", &mgrUser, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("untick = %d: %s", rec.Code, rec.Body.String())
	}
	if nset(t, d, shopdetails.KeySharing) != "off" {
		t.Fatalf("sharing = %q, want off (an untick is always stored)", nset(t, d, shopdetails.KeySharing))
	}
	if nset(t, d, shopdetails.KeyWithdrawPending) == "true" {
		t.Error("withdraw_pending set although nothing was shared")
	}
	if regexp.MustCompile(`value="on" checked`).MatchString(rec.Body.String()) {
		t.Errorf("the re-rendered box is still ticked: %s", rec.Body.String())
	}
	if rec.Header().Get("HX-Retarget") != "#notice-read-choice" {
		t.Errorf("HX-Retarget = %q", rec.Header().Get("HX-Retarget"))
	}
	page := getAs(mux, "/notice-read", &mgrUser).Body.String()
	if regexp.MustCompile(`value="on" checked`).MatchString(page) {
		t.Error("the page renders a ticked box after an untick")
	}
}

func TestTick_UntickSharedDetailsWithdrawsAndRequestsCheckin(t *testing.T) {
	mux, d := noticeMux(t)
	ch := kick7720(d)
	_ = d.Settings.SetMany(t.Context(), map[string]string{shopdetails.KeySharing: "on", shopdetails.KeyStreet: "Market Street", shopdetails.KeyCity: "Leeds"})
	rec := sharingPost(mux, "off", &mgrUser, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("untick = %d: %s", rec.Code, rec.Body.String())
	}
	for k, want := range map[string]string{shopdetails.KeySharing: "off", shopdetails.KeyWithdrawPending: "true", shopdetails.KeyNoticeVersion: "shop-details-notice-v1", shopdetails.KeyStreet: "Market Street"} {
		if got := nset(t, d, k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if !kicked7720(ch) {
		t.Error("a withdrawal must request a check-in now")
	}
	if !strings.Contains(lastAuditPayload(t, d, auditShopDetailsSharing), `"off"`) {
		t.Error("no shop_details_sharing_changed audit row")
	}
	// re-tick
	sharingPost(mux, "on", &mgrUser, nil)
	if nset(t, d, shopdetails.KeySharing) != "on" || nset(t, d, shopdetails.KeyWithdrawPending) != "" {
		t.Errorf("re-tick: sharing=%q pending=%q, want on / empty", nset(t, d, shopdetails.KeySharing), nset(t, d, shopdetails.KeyWithdrawPending))
	}
}

func TestTick_EmptyStateRendersTickedAndSendsNothing(t *testing.T) {
	_, d := noticeMux(t)
	get := func(k string) string { return nset(t, d, k) }
	if block, _ := shopdetails.Report(get); block != nil {
		t.Errorf("state \"\" with no details sends %v", block)
	}
	req := httptest.NewRequest(http.MethodGet, "/notice-read", nil)
	if !noticeReadChoiceView(req, d)["share"].(bool) {
		t.Error("state \"\" must render ticked")
	}
	_ = d.Settings.Set(t.Context(), shopdetails.KeySharing, "off")
	if noticeReadChoiceView(req, d)["share"].(bool) {
		t.Error("state off must render unticked")
	}
}

func TestTick_InvalidStoredCityDoesNotBlockUntick(t *testing.T) {
	mux, d := noticeMux(t)
	_ = d.Settings.SetMany(t.Context(), map[string]string{shopdetails.KeySharing: "on", shopdetails.KeyCity: "\x07bad\x00"})
	if rec := sharingPost(mux, "off", &mgrUser, nil); rec.Code != http.StatusOK || nset(t, d, shopdetails.KeySharing) != "off" {
		t.Fatalf("untick with an invalid city = %d, sharing=%q", rec.Code, nset(t, d, shopdetails.KeySharing))
	}
}

func TestTick_NeedsElevationLikeSettings(t *testing.T) {
	mux, d := noticeMux(t)
	_, cashID := newElevationTestPrincipals(t, d, "mgr-tk", "cash-tk", "445566")
	cash := auth.User{ID: cashID, Role: "cashier"}
	_ = d.Settings.Set(t.Context(), shopdetails.KeySharing, "on")
	rec := sharingPost(mux, "off", &cash, nil)
	if !strings.Contains(rec.Body.String(), "override_pin") {
		t.Fatalf("no PIN prompt: %s", rec.Body.String())
	}
	if nset(t, d, shopdetails.KeySharing) != "on" {
		t.Fatal("an unelevated untick was stored")
	}
	sharingPost(mux, "off", &cash, url.Values{"override_pin": {"445566"}})
	if nset(t, d, shopdetails.KeySharing) != "off" {
		t.Error("a valid manager PIN did not store the untick")
	}
	if rec := sharingPost(mux, "maybe", &mgrUser, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("garbled share = %d, want 400", rec.Code)
	}
}

// Nothing but the tick ever re-ticks: the state "off" survives the page, an
// update to v4, both buttons.
func TestTick_NothingElseWritesSharing(t *testing.T) {
	mux, d := noticeMux(t)
	_ = d.Settings.SetMany(t.Context(), map[string]string{shopdetails.KeySharing: "off", enroll.KeyNoticeVersion: enroll.NoticeVersionV3, enroll.KeyNoticeShownAt: "2025-01-01T00:00:00Z"}) // fixed-date:ok stored string
	getAs(mux, "/notice-read?prompt=1", &mgrUser)
	postForm(mux, "/api/notice-read/later", url.Values{}, &mgrUser)
	postForm(mux, "/api/notice-read/confirm", confirmForm(nil), &mgrUser)
	if got := nset(t, d, shopdetails.KeySharing); got != "off" {
		t.Errorf("sharing = %q after update/page/later/confirm, want off", got)
	}
}

// ---- the gate ----

func noticeGateFixture(t *testing.T) (http.Handler, *common.Deps) {
	t.Helper()
	t.Setenv("UT_AUTH", "on")
	_, _, d := newFullAuthDeps(t)
	_ = d.Settings.Set(t.Context(), "setup.completed", "true")
	stub := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("PAGE")) })
	return noticeReadGate(stub, d), d
}

func TestNoticeGate_ManagerRedirectedOnceNeverOverASale(t *testing.T) {
	h, _ := noticeGateFixture(t)
	rec := serveGate(h, gateReq("GET", "/settings", nil), &mgrUser)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/notice-read?prompt=1&next=%2Fsettings" {
		t.Fatalf("code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	// same session again: no second redirect
	if rec := serveGate(h, gateReq("GET", "/reports", nil), &mgrUser); rec.Code != http.StatusOK {
		t.Errorf("second navigation in the session = %d, want no redirect", rec.Code)
	}
	for _, p := range []string{"/", "/tables", "/orders", "/open-orders", "/self-order/x", "/api/pos/x", "/ui/anything", "/kitchen-display/1", "/help/x", "/notice-read", "/name-shop"} {
		fresh, _ := noticeGateFixture(t)
		if rec := serveGate(fresh, gateReq("GET", p, nil), &mgrUser); rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d: the gate must never act there (checkout, customer pages, APIs)", p, rec.Code)
		}
	}
}

func TestNoticeGate_NotForCashierJoinedDemoOrBoosted(t *testing.T) {
	h, _ := noticeGateFixture(t)
	if rec := serveGate(h, gateReq("GET", "/settings", nil), &cashUser); rec.Code != http.StatusOK {
		t.Errorf("cashier = %d", rec.Code)
	}
	if rec := serveGate(h, gateReq("GET", "/settings", nil), nil); rec.Code != http.StatusOK {
		t.Errorf("anonymous = %d", rec.Code)
	}
	j, jd := noticeGateFixture(t)
	_ = jd.Settings.Set(t.Context(), "sync.primary_url", "http://main.local:8080")
	if rec := serveGate(j, gateReq("GET", "/settings", nil), &mgrUser); rec.Code != http.StatusOK {
		t.Errorf("joined till = %d, want no automatic prompt", rec.Code)
	}
	dm, dd := noticeGateFixture(t)
	demoDeps(t, dd)
	if rec := serveGate(dm, gateReq("GET", "/settings", nil), &mgrUser); rec.Code != http.StatusOK {
		t.Errorf("demo = %d", rec.Code)
	}
	b, _ := noticeGateFixture(t)
	rec := serveGate(b, gateReq("GET", "/settings", map[string]string{"HX-Request": "true", "HX-Boosted": "true", httpx.ShellNavHeader: "1"}), &mgrUser)
	if rec.Header().Get("HX-Redirect") != "/notice-read?prompt=1&next=%2Fsettings" {
		t.Errorf("boosted: HX-Redirect=%q code=%d", rec.Header().Get("HX-Redirect"), rec.Code)
	}
}

func TestNoticeGate_NameShopWinsAndReceiptSilences(t *testing.T) {
	_, d := noticeGateFixture(t)
	stub := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("PAGE")) })
	chain := nameShopGate(noticeReadGate(stub, d), d)
	_ = d.Settings.Set(t.Context(), common.KeyStoreName, "My Store")
	rec := serveGate(chain, gateReq("GET", "/reports", nil), &mgrUser)
	if !strings.HasPrefix(rec.Header().Get("Location"), "/name-shop") {
		t.Fatalf("both due: Location = %q, name-shop must win", rec.Header().Get("Location"))
	}
	_ = d.Settings.SetMany(t.Context(), map[string]string{common.KeyStoreName: "Corner Shop", "till.name": "Front", shopdetails.KeyCity: "Leeds"})
	_ = d.Settings.SetMany(t.Context(), noticeread.Receipt(noticeread.State{}, noticeread.ReadInput{Now: time.Now(), Locale: "en", Surface: "settings", By: "m1"}))
	if rec := serveGate(chain, gateReq("GET", "/reports", nil), &mgrUser); rec.Code != http.StatusOK {
		t.Errorf("with a receipt the gate acted: %d", rec.Code)
	}
}

func TestPromptedSessionsAreBounded(t *testing.T) {
	p := newPromptedSessions(256)
	for i := 0; i < 1000; i++ {
		p.add(string(rune('a'+i%26)) + strings.Repeat("x", i%7) + time.Duration(i).String())
	}
	if len(p.set) > 256 || len(p.order) > 256 {
		t.Errorf("set holds %d entries, want at most 256", len(p.set))
	}
}

// ---- the banner ----

func TestNoticeBanner_OnlyBetweenPromptsNeverOverASale(t *testing.T) {
	mux, d := noticeMux(t)
	_ = d.Settings.SetMany(t.Context(), map[string]string{"setup.completed": "true", common.KeyStoreName: "Corner Shop"})
	poll := func(ref string, u *auth.User) string {
		req := httptest.NewRequest(http.MethodGet, "/ui/notice-read-banner", nil)
		if ref != "" {
			req.Header.Set("Referer", "http://till.local"+ref)
		}
		if u != nil {
			req = auth.WithUser(req, *u)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return strings.TrimSpace(rec.Body.String())
	}
	if body := poll("/reports", &mgrUser); body != "" {
		t.Fatalf("banner before any prompt: %q", body)
	}
	postForm(mux, "/api/notice-read/later", url.Values{}, &mgrUser)
	body := poll("/reports", &mgrUser)
	if !strings.Contains(body, `data-testid="notice-read-banner"`) || !strings.Contains(html.UnescapeString(body), readEN(t)["notice.read.banner"]) {
		t.Fatalf("no banner between prompts: %q", body)
	}
	for name, tc := range map[string]struct {
		ref string
		u   *auth.User
	}{"cashier": {"/reports", &cashUser}, "sale screen": {"/", &mgrUser}, "notice page": {"/notice-read", &mgrUser}, "name-shop": {"/name-shop", &mgrUser}} {
		if b := poll(tc.ref, tc.u); b != "" {
			t.Errorf("%s: banner shown: %q", name, b)
		}
	}
	// at most one banner: the shop-details reminder steps aside
	_ = d.Settings.SetMany(t.Context(), map[string]string{"till.name": "Front Counter", shopdetails.KeyCity: "Leeds", "setup.completed_at": "2020-01-01T00:00:00Z"}) // fixed-date:ok well in the past
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/shop-details-notice", nil), mgrUser)
	req.Header.Set("Referer", "http://till.local/reports")
	if shopDetailsReminderDue(req, d) {
		t.Error("the shop-details reminder shows beside the notice-read banner")
	}
	// after a receipt the banner is gone
	postForm(mux, "/api/notice-read/confirm", confirmForm(nil), &mgrUser)
	if b := poll("/reports", &mgrUser); b != "" {
		t.Errorf("banner after the receipt: %q", b)
	}
}

func TestChangedLine_OnlyWhenAVersionSummaryExists(t *testing.T) {
	tr := func(k string) string {
		switch k {
		case "notice.read.changed":
			return "This notice has changed since you last read it. What changed: %s"
		case "notice.read.changed.checkin-notice-v9":
			return "the retention period"
		}
		return k
	}
	if got := changedLine("checkin-notice-v4", tr); got != "" {
		t.Errorf("v4 has no summary key, line = %q", got)
	}
	if got, want := changedLine("checkin-notice-v9", tr), "This notice has changed since you last read it. What changed: the retention period"; got != want {
		t.Errorf("line = %q, want %q", got, want)
	}
}

// ---- wizard ----

func TestWizard_Step7NoticeAndFinishRecords(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pressed bool
	}{{"not pressed", false}, {"pressed", true}} {
		t.Run(tc.name, func(t *testing.T) {
			mux, _, d := newFullAuthDeps(t)
			extra := url.Values{}
			if tc.pressed {
				extra.Set("notice_read", "1")
			}
			rec := postForm(mux, "/api/setup", wizardForm7717(extra), nil)
			if rec.Code != http.StatusOK && rec.Code != http.StatusSeeOther && rec.Code != http.StatusNoContent {
				t.Fatalf("finish = %d: %s", rec.Code, rec.Body.String())
			}
			if nset(t, d, "setup.completed") != "true" {
				t.Fatal("Finish did not complete setup: the toggle must never block it")
			}
			if !tc.pressed {
				if nset(t, d, noticeread.KeyReadAt) != "" {
					t.Error("a receipt without the press")
				}
				if nset(t, d, noticeread.KeyPostponedCount) != "1" || nset(t, d, noticeread.KeyShownCount) != "1" || nset(t, d, noticeread.KeyPostponedUntil) == "" {
					t.Errorf("not pressed: postponed=%q shown=%q until=%q, want 1 / 1 / set", nset(t, d, noticeread.KeyPostponedCount), nset(t, d, noticeread.KeyShownCount), nset(t, d, noticeread.KeyPostponedUntil))
				}
				return
			}
			for k, want := range map[string]string{noticeread.KeyReadSurface: "wizard", noticeread.KeyReadBy: "setup", noticeread.KeyReadCheckinVersion: "checkin-notice-v4"} {
				if got := nset(t, d, k); got != want {
					t.Errorf("%s = %q, want %q", k, got, want)
				}
			}
			if got := noticeread.Load(t.Context(), d.Settings).Block()["actor_role"]; got != "setup" {
				t.Errorf("actor_role = %v, want setup", got)
			}
		})
	}
}

func TestWizardTemplate_Step7HasNoticeNoTickNoLaterButton(t *testing.T) {
	raw, err := os.ReadFile(repoPath("web/ui/pages/setup.html"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	start := strings.Index(s, `<!-- Step 7`)
	end := start + strings.Index(s[start:], `Step 8`)
	if start < 0 || end <= start {
		t.Fatal("cannot find step 7 in setup.html")
	}
	step := s[start:end]
	for _, want := range []string{"registration.notice.v4.receipt", "notice.read.receipt_setup", "notice.read.effect", "notice.read.sent_wizard", "notice.read.stop_wizard_v2", `data-testid="notice-read-toggle"`, `type="button"`} {
		if !strings.Contains(step, want) {
			t.Errorf("step 7 lacks %s", want)
		}
	}
	for _, bad := range []string{`type="checkbox"`, "notice.read.later", "notice.read.receipt\"", `name="share_details"`} {
		if strings.Contains(step, bad) {
			t.Errorf("step 7 contains %s", bad)
		}
	}
}

// T-sync: every template that renders the v3 body also renders the v4
// sentence (Settings Privacy, Shop details, name-shop, wizard).
func TestEveryTemplateWithTheV3BodyHasTheV4Sentence(t *testing.T) {
	n := 0
	for _, f := range []string{"web/ui/partials/checkin_notice.html", "web/ui/pages/setup.html"} {
		raw, err := os.ReadFile(repoPath(f))
		if err != nil {
			t.Fatal(err)
		}
		s := string(raw)
		if strings.Contains(s, `T "registration.notice.v3.body"`) {
			n++
			if !strings.Contains(s, `T "registration.notice.v4.receipt"`) {
				t.Errorf("%s renders the v3 body without the v4 sentence", f)
			}
		}
	}
	if n != 2 {
		t.Fatalf("found %d templates with the v3 body, want 2 (partial + wizard)", n)
	}
	// the partial is the one copy for Privacy, Shop details and name-shop
	for _, f := range []string{"web/ui/pages/name_shop.html", "web/ui/pages/settings.html"} {
		raw, _ := os.ReadFile(repoPath(f))
		if strings.Contains(string(raw), `T "registration.notice.v3.body"`) {
			t.Errorf("%s renders the body itself instead of the shared partial", f)
		}
	}
}

// T-parity: the stop sentences of the screen repeat the v3 stop hint's
// wording; this fails when one side is edited (for example by #2883).
func TestStopWordingParity(t *testing.T) {
	en := readEN(t)
	screen, hint := en["notice.read.stop_v2"], en["registration.notice.v4.stop_hint"]
	for _, must := range []string{
		"Send usage facts", "Settings > Privacy",
		// ut-docs#7740 round 2 (legal 2026-12-05): the stop asks for deletion, the email route stays.
		"also asks us to delete your shop name, till name and city from our cloud",
		"email support@universaltill.com and we will delete it",
	} {
		if !strings.Contains(screen, must) || !strings.Contains(hint, must) {
			t.Errorf("stop wording %q missing on one side (screen=%v hint=%v)", must, strings.Contains(screen, must), strings.Contains(hint, must))
		}
	}
	for _, must := range []string{"if your shop has an account, cloud features still send its names", "version, country and till code"} {
		if !strings.Contains(screen, must) || !strings.Contains(hint, must) {
			t.Errorf("limit sentence %q missing on one side", must)
		}
	}
	for _, k := range []string{"notice.read.sent", "notice.read.why", "notice.read.never"} {
		if en[k] == "" {
			t.Errorf("%s missing", k)
		}
	}
	for _, kw := range []string{"run and support", "recognise your shop", "which versions are in use", "keep the service secure", "count how many tills and shops", "where it is used", "legitimate interests"} {
		if !strings.Contains(en["notice.read.why"], kw) {
			t.Errorf("notice.read.why lost the purpose %q", kw)
		}
	}
}

// The reminder must never sit on a sale: the screen's own routes are not
// reachable from the sale surfaces' exempt paths by the gate.
func TestNoticeRoutesAreDeniedInTheDemo(t *testing.T) {
	for _, p := range []string{"GET /notice-read", "POST /api/notice-read/confirm", "POST /api/notice-read/later", "POST /api/notice-read/sharing"} {
		if !demoDeniedRoutes[p] || demoAllowedRoutes[p] {
			t.Errorf("%q must be denied in the demo", p)
		}
	}
	if !demoAllowedRoutes["GET /ui/notice-read-banner"] {
		t.Error("the banner poll must stay allowed (empty in the demo)")
	}
}

func readEN(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(repoPath("web/locales/en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// repoPath is a file in the repository, whatever the test's working directory.
func repoPath(rel string) string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", rel)
}
