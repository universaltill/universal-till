package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Onboarding cloud tile (owner 2026-12-07): the Menu's first tile and the
// "Start your cloud" page behind it (/cloud).

// --- Menu first tile -------------------------------------------------------

func getMenuAs(t *testing.T, role string) string {
	t.Helper()
	mux, d := newMenuPageTestDeps(t, []common.MenuItem{{Href: "/inventory", Label: "nav.inventory"}})
	return getMenuWith(t, mux, d, role)
}

func getMenuWith(t *testing.T, mux *http.ServeMux, d *common.Deps, role string) string {
	t.Helper()
	if d.AuthSvc == nil {
		d.AuthSvc = auth.NewService(d.Db) // the menu's visibility rules ask the permission service
	}
	req := httptest.NewRequest(http.MethodGet, "/menu", nil)
	if role != "" {
		req = auth.WithUser(req, auth.User{ID: "u1", Role: role})
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /menu as %q = %d: %s", role, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func TestMenuCloudTile_FreeTillInvitesToStartTheTrialAndComesFirst(t *testing.T) {
	body := getMenuAs(t, "manager")
	for _, want := range []string{`data-testid="menu-cloud-tile"`, `href="/cloud"`, `data-icon="shield"`,
		"Keep your shop safe in the cloud", "Start your free trial"} {
		if !strings.Contains(body, want) {
			t.Fatalf("free till menu missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "Your plan:") {
		t.Fatalf("a free till must not show a plan tile:\n%s", body)
	}
	grid := body[strings.Index(body, `class="menu-grid"`):]
	if first := strings.Index(grid, `<a class="menu-tile`); first < 0 || !strings.HasPrefix(grid[first:], `<a class="menu-tile menu-tile-cloud`) {
		t.Fatalf("the cloud tile must be the first tile of the grid:\n%s", grid)
	}
}

func TestMenuCloudTile_PaidPlanShowsThePlanNameAndChange(t *testing.T) {
	mux, d := newMenuPageTestDeps(t, []common.MenuItem{{Href: "/inventory", Label: "nav.inventory"}})
	seedEntitlement(t, d, subscriptionSeed("active-fresh")) // plan "shop"
	body := getMenuWith(t, mux, d, "manager")
	for _, want := range []string{`data-testid="menu-cloud-tile"`, `href="/settings#subscription"`, "Your plan: Shop", "Change or renew", "is-paid"} {
		if !strings.Contains(body, want) {
			t.Fatalf("paid till menu missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "Start your free trial") || strings.Contains(body, `href="/cloud"`) {
		t.Fatalf("a paid till must not be pitched a trial or linked to /cloud:\n%s", body)
	}
}

// ADR-0194 s2.3: store builds show a plan, never a purchase verb.
func TestMenuCloudTile_PaidPlanOnIOSHasNoPurchaseVerb(t *testing.T) {
	withPlanPurchasePlatform(t, "ios")
	mux, d := newMenuPageTestDeps(t, nil)
	seedEntitlement(t, d, subscriptionSeed("active-fresh"))
	body := getMenuWith(t, mux, d, "manager")
	for _, want := range []string{"Your plan: Shop", "Plan details", `href="/settings#subscription"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("iOS paid tile missing %q:\n%s", want, body)
		}
	}
	for _, bad := range []string{"Change or renew", "renew", "Start your free trial"} {
		if strings.Contains(body, bad) {
			t.Fatalf("iOS paid tile must not say %q:\n%s", bad, body)
		}
	}
}

func TestMenuCloudTile_LapsedPlanIsPitchedLikeFree(t *testing.T) {
	mux, d := newMenuPageTestDeps(t, nil)
	seedEntitlement(t, d, subscriptionSeed("lapsed"))
	body := getMenuWith(t, mux, d, "manager")
	if !strings.Contains(body, "Start your free trial") || strings.Contains(body, "Your plan:") {
		t.Fatalf("a lapsed plan is not a paid plan:\n%s", body)
	}
}

func TestMenuCloudTile_CashierAndAnonymousNeverSeeIt(t *testing.T) {
	t.Setenv("UT_AUTH", "") // permissions are enforced
	for _, role := range []string{"cashier"} {
		if body := getMenuAs(t, role); strings.Contains(body, "menu-cloud-tile") || strings.Contains(body, `href="/cloud"`) {
			t.Fatalf("%s must not see the cloud tile:\n%s", role, body)
		}
	}
}

func TestMenuCloudTile_IOSBuildSaysConnectThisTill(t *testing.T) {
	withPlanPurchasePlatform(t, "ios")
	body := getMenuAs(t, "manager")
	if !strings.Contains(body, "Connect this till") || strings.Contains(body, "Start your free trial") {
		t.Fatalf("iOS tile must say Connect this till, never a trial:\n%s", body)
	}
}

func TestMenuCloudTile_NotOnAPublicDemoTill(t *testing.T) {
	mux, d := newMenuPageTestDeps(t, nil)
	d.Cfg.Demo = true
	if body := getMenuWith(t, mux, d, "manager"); strings.Contains(body, "menu-cloud-tile") {
		t.Fatalf("a demo till never connects, so no cloud tile:\n%s", body)
	}
}

// --- /cloud page -----------------------------------------------------------

func newCloudConnectMux(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	mux, _, d := newFullAuthDeps(t)
	registerCloudConnect(mux, d, data.NewPOSRepo(d.Db))
	return mux, d
}

func getCloudPage(mux *http.ServeMux, u *auth.User) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/cloud", nil)
	if u != nil {
		req = auth.WithUser(req, *u)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestCloudPage_ManagerSeesTermsCardFirstThenOneEmailBoxAndOneButton(t *testing.T) {
	mux, _ := newCloudConnectMux(t)
	rec := getCloudPage(mux, &mgrUser)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /cloud = %d: %s", rec.Code, body)
	}
	for _, want := range []string{"Keep your shop safe in the cloud", `data-testid="cloud-terms"`,
		`name="accept_terms" required`, `name="email"`, "Start free trial", `href="/settings#settings-tills-shop"`,
		"I already have an account: use a pairing code", `hx-post="/api/enrol/claim-email"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("/cloud missing %q:\n%s", want, body)
		}
	}
	if n := strings.Count(body, `type="submit"`); n != 1 {
		t.Fatalf("want exactly one submit button, got %d", n)
	}
	if t1, e1 := strings.Index(body, `data-testid="cloud-terms"`), strings.Index(body, `name="email"`); t1 > e1 {
		t.Fatal("the terms card must come before the email box")
	}
	if strings.Contains(body, "not safe") {
		t.Fatal("no absolute 'not safe' claims")
	}
}

func TestCloudPage_TermsCheckboxGoneOnceAccepted(t *testing.T) {
	mux, d := newCloudConnectMux(t)
	if err := enroll.RecordTermsAcceptance(t.Context(), d.Settings, "en"); err != nil {
		t.Fatal(err)
	}
	body := getCloudPage(mux, &mgrUser).Body.String()
	if strings.Contains(body, `name="accept_terms"`) || !strings.Contains(body, `data-testid="terms-accepted"`) {
		t.Fatalf("accepted terms must show the tick line, not the checkbox:\n%s", body)
	}
}

func TestCloudPage_CashierRefused(t *testing.T) {
	t.Setenv("UT_AUTH", "")
	mux, _ := newCloudConnectMux(t)
	if rec := getCloudPage(mux, &cashUser); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier GET /cloud = %d, want 403", rec.Code)
	}
}

func TestCloudPage_StandAloneTillHasNoViaMainNote(t *testing.T) {
	// A stand-alone till shows the form, not the joined-till note.
	mux, _ := newCloudConnectMux(t)
	if body := getCloudPage(mux, &mgrUser).Body.String(); strings.Contains(body, "joined to a main till") {
		t.Fatal("a stand-alone till must not show the via-main note")
	}
}

func TestCloudPage_IOSButtonSaysConnectNoTrial(t *testing.T) {
	withPlanPurchasePlatform(t, "ios")
	mux, _ := newCloudConnectMux(t)
	body := getCloudPage(mux, &mgrUser).Body.String()
	if strings.Contains(body, "Start free trial") || !strings.Contains(body, "Connect this till") {
		t.Fatalf("iOS button must not say trial:\n%s", body)
	}
}

// claimCloud fakes the cloud's terms and claim-email endpoints; claimStatus 0 = 202.
type claimCloud struct {
	srv         *httptest.Server
	claimCalls  atomic.Int32
	termsCalls  atomic.Int32
	claimStatus int
	retryAfter  string // Retry-After header on a refused claim
}

func newClaimCloud(t *testing.T, d *common.Deps, claimStatus int) *claimCloud {
	t.Helper()
	cc := &claimCloud{claimStatus: claimStatus}
	reg := newRegisteredTill(t, d) // registers against its own fake cloud, then we repoint
	_ = reg
	m := http.NewServeMux()
	m.HandleFunc("POST /api/v1/stores/terms", func(w http.ResponseWriter, r *http.Request) {
		cc.termsCalls.Add(1)
		_, _ = w.Write([]byte(`{"data":{"store_id":"store-t","terms_version":"` + enroll.TermsVersion + `","terms_locale":"en","accepted_at":"` + "2026-10-22T10:00:00Z" + `"}}`))
	})
	m.HandleFunc("POST /api/v1/stores/claim-email", func(w http.ResponseWriter, r *http.Request) {
		cc.claimCalls.Add(1)
		if cc.claimStatus != 0 {
			if cc.retryAfter != "" {
				w.Header().Set("Retry-After", cc.retryAfter)
			}
			w.WriteHeader(cc.claimStatus)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	cc.srv = httptest.NewServer(m)
	t.Cleanup(cc.srv.Close)
	d.Cfg.Marketplace.EndpointURL = cc.srv.URL + "/api"
	return cc
}

func TestClaimEmail_TermsRequiredBeforeAnythingElseIsChecked(t *testing.T) {
	mux, d := newCloudConnectMux(t)
	cc := newClaimCloud(t, d, 0)
	// No tick and a bad email: the terms answer comes first.
	rec := postForm(mux, "/api/enrol/claim-email", url.Values{"email": {"nonsense"}}, &mgrUser)
	body := rec.Body.String()
	if !strings.Contains(body, "Tick the box to accept the Universal Till Merchant Terms.") {
		t.Fatalf("want the terms-required answer, got %s", body)
	}
	if cc.claimCalls.Load() != 0 || cc.termsCalls.Load() != 0 || settingVal(t, d, "marketplace.terms_version") != "" {
		t.Fatal("nothing may be recorded or sent before the terms are accepted")
	}
}

func TestClaimEmail_TermsTickedBadEmailRecordsNothing(t *testing.T) {
	mux, d := newCloudConnectMux(t)
	cc := newClaimCloud(t, d, 0)
	rec := postForm(mux, "/api/enrol/claim-email", url.Values{"accept_terms": {"on"}, "email": {"nonsense"}}, &mgrUser)
	if !strings.Contains(rec.Body.String(), "That email address does not look right.") {
		t.Fatalf("got %s", rec.Body.String())
	}
	if cc.claimCalls.Load() != 0 || settingVal(t, d, "marketplace.terms_version") != "" {
		t.Fatal("a bad email must not record the terms or call the cloud")
	}
}

func TestClaimEmail_HappyPathRecordsTermsSendsThenClaims(t *testing.T) {
	mux, d := newCloudConnectMux(t)
	cc := newClaimCloud(t, d, 0)
	rec := postForm(mux, "/api/enrol/claim-email", url.Values{"accept_terms": {"on"}, "email": {"owner@example.com"}}, &mgrUser)
	body := rec.Body.String()
	const wantSent = "We sent a link to owner@example.com. Open it on any phone or computer, sign in or create your account with that email address, and this shop is connected. The link works for 1 hour."
	if !strings.Contains(body, `data-testid="cloud-email-sent"`) || !strings.Contains(body, wantSent) || strings.Contains(body, `class="error"`) {
		t.Fatalf("got %s", body)
	}
	if cc.termsCalls.Load() != 1 || cc.claimCalls.Load() != 1 || settingVal(t, d, "marketplace.terms_version") != enroll.TermsVersion {
		t.Fatalf("terms sent %d, claim %d, stored %q", cc.termsCalls.Load(), cc.claimCalls.Load(), settingVal(t, d, "marketplace.terms_version"))
	}
}

// A space typed into the address ("gmail. com", seen on the Aravira tablet) is
// removed instead of refused: an address has none.
func TestClaimEmail_SpacesInsideTheAddressAreRemoved(t *testing.T) {
	mux, d := newCloudConnectMux(t)
	cc := newClaimCloud(t, d, 0)
	rec := postForm(mux, "/api/enrol/claim-email", url.Values{"accept_terms": {"on"}, "email": {" owner@gmail. com "}}, &mgrUser)
	body := rec.Body.String()
	if !strings.Contains(body, "We sent a link to owner@gmail.com.") || strings.Contains(body, `class="error"`) || cc.claimCalls.Load() != 1 {
		t.Fatalf("claims %d, got %s", cc.claimCalls.Load(), body)
	}
}

// The cloud endpoint does not exist yet: a 404 is a calm sentence, never a raw error.
func TestClaimEmail_404AnswersEmailLinksNotAvailableYet(t *testing.T) {
	mux, d := newCloudConnectMux(t)
	_ = newClaimCloud(t, d, http.StatusNotFound)
	rec := postForm(mux, "/api/enrol/claim-email", url.Values{"accept_terms": {"on"}, "email": {"owner@example.com"}}, &mgrUser)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "Email links are not available yet. Use a pairing code.") {
		t.Fatalf("404 = %d %s, want the graceful sentence", rec.Code, body)
	}
	for _, raw := range []string{"404", "returned", "claim-email", "Not Found"} {
		if strings.Contains(body, raw) {
			t.Fatalf("raw error text %q leaked: %s", raw, body)
		}
	}
}

func TestClaimEmail_UnregisteredTillSaysSo(t *testing.T) {
	mux, d := newCloudConnectMux(t)
	rec := postForm(mux, "/api/enrol/claim-email", url.Values{"accept_terms": {"on"}, "email": {"owner@example.com"}}, &mgrUser)
	body := rec.Body.String()
	if !strings.Contains(body, "This till is not registered yet.") || strings.Contains(body, `data-testid="cloud-email-sent"`) {
		t.Fatalf("got %s", body)
	}
	_ = d
}

func TestClaimEmail_CashierGetsThePinPromptNotTheClaim(t *testing.T) {
	t.Setenv("UT_AUTH", "")
	mux, d := newCloudConnectMux(t)
	cc := newClaimCloud(t, d, 0)
	rec := postForm(mux, "/api/enrol/claim-email", url.Values{"accept_terms": {"on"}, "email": {"owner@example.com"}}, &cashUser)
	body := rec.Body.String()
	if !strings.Contains(body, "elevation-dialog") || !strings.Contains(body, "/api/enrol/claim-email") || !strings.Contains(body, `name="email"`) {
		t.Fatalf("cashier = %s, want an elevation prompt carrying the email", body)
	}
	if cc.claimCalls.Load() != 0 || cc.termsCalls.Load() != 0 || settingVal(t, d, "marketplace.terms_version") != "" {
		t.Fatal("an unapproved request recorded terms or called the cloud")
	}
}

func TestCloudPage_PaidShopIsSentToTheSubscriptionCardNotThePitch(t *testing.T) {
	mux, d := newCloudConnectMux(t)
	seedEntitlement(t, d, subscriptionSeed("active-fresh"))
	rec := getCloudPage(mux, &mgrUser)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings#subscription" {
		t.Fatalf("paid GET /cloud = %d Location %q, want 303 /settings#subscription", rec.Code, rec.Header().Get("Location"))
	}
	if strings.Contains(rec.Body.String(), "Start free trial") {
		t.Fatal("a paid shop must not see the trial pitch")
	}
}

func TestCloudPage_LapsedShopStillSeesThePitch(t *testing.T) {
	mux, d := newCloudConnectMux(t)
	seedEntitlement(t, d, subscriptionSeed("lapsed"))
	if rec := getCloudPage(mux, &mgrUser); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Start free trial") {
		t.Fatalf("lapsed GET /cloud = %d, want the pitch", rec.Code)
	}
}

func TestCloudPage_EmailHelpDoesNotPromiseTheLinkWorksToday(t *testing.T) {
	mux, _ := newCloudConnectMux(t)
	body := getCloudPage(mux, &mgrUser).Body.String()
	if strings.Contains(body, "not available yet") || strings.Contains(body, "connected by itself") || !strings.Contains(body, "I already have an account: use a pairing code") {
		t.Fatalf("email help must be honest about availability:\n%s", body)
	}
}

func TestClaimEmail_PinPromptHasItsOwnSummary(t *testing.T) {
	t.Setenv("UT_AUTH", "")
	mux, d := newCloudConnectMux(t)
	_ = newClaimCloud(t, d, 0)
	body := postForm(mux, "/api/enrol/claim-email", url.Values{"accept_terms": {"on"}, "email": {"owner@example.com"}}, &cashUser).Body.String()
	if !strings.Contains(body, "Accept the terms and ask the cloud to email a link that connects this shop.") ||
		strings.Contains(body, "Generate a new store-claim code") {
		t.Fatalf("PIN prompt summary wrong:\n%s", body)
	}
}

func TestClaimEmail_401SaysTheCredentialWasRefusedNotCheckTheConnection(t *testing.T) {
	mux, d := newCloudConnectMux(t)
	_ = newClaimCloud(t, d, http.StatusUnauthorized)
	body := postForm(mux, "/api/enrol/claim-email", url.Values{"accept_terms": {"on"}, "email": {"owner@example.com"}}, &mgrUser).Body.String()
	if !strings.Contains(body, "This till is not connected to its shop right now.") || strings.Contains(body, "Check the connection") {
		t.Fatalf("401 = %s, want the claim_unauthorized sentence", body)
	}
}

// Terms the cloud already has are not re-sent or re-audited on every press.
func TestClaimEmail_SecondPressDoesNotResendTermsOrAuditAgain(t *testing.T) {
	mux, d := newCloudConnectMux(t)
	cc := newClaimCloud(t, d, 0)
	form := url.Values{"accept_terms": {"on"}, "email": {"owner@example.com"}}
	for i := 0; i < 2; i++ {
		if b := postForm(mux, "/api/enrol/claim-email", form, &mgrUser).Body.String(); !strings.Contains(b, "cloud-email-sent") {
			t.Fatalf("press %d = %s", i+1, b)
		}
	}
	var n int
	_ = d.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'terms_accepted'`).Scan(&n)
	if cc.termsCalls.Load() != 1 || n != 1 || cc.claimCalls.Load() != 2 {
		t.Fatalf("terms sent %d (want 1), audit rows %d (want 1), claim calls %d (want 2)", cc.termsCalls.Load(), n, cc.claimCalls.Load())
	}
}

func TestCloudLocale_HostileLangIsClampedAndNeverSent(t *testing.T) {
	mux, d := newCloudConnectMux(t)
	var sent string
	_ = newClaimCloud(t, d, 0) // registers the till; its cloud is replaced below
	// Capture the locale the cloud receives.
	m := http.NewServeMux()
	m.HandleFunc("POST /api/v1/stores/terms", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{}}`))
	})
	m.HandleFunc("POST /api/v1/stores/claim-email", func(w http.ResponseWriter, r *http.Request) {
		b := make([]byte, 512)
		n, _ := r.Body.Read(b)
		sent = string(b[:n])
		w.WriteHeader(http.StatusAccepted)
	})
	srv := httptest.NewServer(m)
	defer srv.Close()
	d.Cfg.Marketplace.EndpointURL = srv.URL + "/api"
	hostile := "xx" + strings.Repeat("A", 300) + `"},{"x":"`
	postForm(mux, "/api/enrol/claim-email?lang="+url.QueryEscape(hostile), url.Values{"accept_terms": {"on"}, "email": {"owner@example.com"}}, &mgrUser)
	if sent == "" || strings.Contains(sent, "AAAA") || !strings.Contains(sent, `"locale":"en"`) {
		t.Fatalf("cloud got %q, want the till's own locale en", sent)
	}
	if got := cloudLocale("TR_tr"); got != "tr" {
		t.Fatalf("cloudLocale(TR_tr) = %q, want tr", got)
	}
	if got := cloudLocale("x"); got != "en" {
		t.Fatalf("cloudLocale(x) = %q, want en", got)
	}
}

// ADR-0253: each cloud answer has its own plain sentence.
func TestClaimEmail_EachCloudStatusHasItsOwnSentence(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		retryAfter string
		want       string
	}{
		{"400 invalid email", 400, "", "The cloud did not accept that email address. Check it and try again."},
		{"409 already claimed", 409, "", "This shop already has an owner. Its plan is under Settings → Tills &amp; devices → Shop and sync → Your plan."},
		{"429 no header", 429, "", "Too many requests. Please try again later."},
		{"429 with Retry-After 1800", 429, "1800", "Too many requests. Please try again in 30 minutes."},
		{"429 with Retry-After 90", 429, "90", "Too many requests. Please try again in 2 minutes."},
		{"503 mail down", 503, "", "Email is not available right now. Use a pairing code."},
		{"404 not there", 404, "", "Email links are not available yet. Use a pairing code."},
		{"500 anything else", 500, "", "Email links are not available yet. Use a pairing code."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mux, d := newCloudConnectMux(t)
			cc := newClaimCloud(t, d, tc.status)
			cc.retryAfter = tc.retryAfter
			body := postForm(mux, "/api/enrol/claim-email", url.Values{"accept_terms": {"on"}, "email": {"owner@example.com"}}, &mgrUser).Body.String()
			if !strings.Contains(body, tc.want) || strings.Contains(body, "cloud-email-sent") {
				t.Fatalf("status %d = %s, want %q", tc.status, body, tc.want)
			}
		})
	}
}

// --- A plan the cloud granted is learnt when the page opens (Aravira 2026-12-18) ---

// resetKickFloor clears the shared 5 s check-in throttle so a test's open is the first kick.
func resetKickFloor(t *testing.T) {
	t.Helper()
	refreshKickMu.Lock()
	refreshLastKick = time.Time{}
	refreshKickMu.Unlock()
	t.Cleanup(func() {
		refreshKickMu.Lock()
		refreshLastKick = time.Time{}
		refreshKickMu.Unlock()
	})
}

// fakeCheckinGrantsShop plays the cloudsync loop: the first kick it sees writes the
// plan the cloud now holds (Shop, active) and a fresh last_confirmed_at, as a real answered check-in does.
func fakeCheckinGrantsShop(t *testing.T, d *common.Deps) {
	t.Helper()
	d.CloudSyncNow = make(chan struct{}, 1)
	go func() {
		<-d.CloudSyncNow
		for k, v := range subscriptionSeed("active-fresh") {
			_ = d.Settings.Set(context.Background(), k, v)
		}
		_ = d.Settings.Set(context.Background(), entitlement.KeyLastConfirmedAt, time.Now().UTC().Add(2*time.Second).Format(time.RFC3339))
	}()
}

func TestCloudPage_PlanGrantedInTheCloudIsLearntOnOpenNotPitchedAsLocal(t *testing.T) {
	resetKickFloor(t)
	old := cloudPageRefreshWait
	cloudPageRefreshWait = 3 * time.Second
	t.Cleanup(func() { cloudPageRefreshWait = old })
	mux, d := newCloudConnectMux(t)
	newRegisteredTill(t, d)
	seedEntitlement(t, d, subscriptionSeed("lapsed")) // the till's cache: no paid plan
	fakeCheckinGrantsShop(t, d)
	rec := getCloudPage(mux, &mgrUser)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings#subscription" {
		t.Fatalf("GET /cloud after the cloud granted a plan = %d Location %q, want 303 /settings#subscription (no trial pitch)", rec.Code, rec.Header().Get("Location"))
	}
}

func TestCloudPage_OfflineTillStillShowsThePitchAfterAShortWait(t *testing.T) {
	resetKickFloor(t)
	old := cloudPageRefreshWait
	cloudPageRefreshWait = 400 * time.Millisecond
	t.Cleanup(func() { cloudPageRefreshWait = old })
	mux, d := newCloudConnectMux(t)
	newRegisteredTill(t, d)
	seedEntitlement(t, d, subscriptionSeed("lapsed"))
	d.CloudSyncNow = make(chan struct{}, 1) // nobody answers: offline
	start := time.Now()
	rec := getCloudPage(mux, &mgrUser)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Start free trial") {
		t.Fatalf("offline GET /cloud = %d, want the pitch", rec.Code)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("the page waited %v for a cloud that never answered", took)
	}
	if len(d.CloudSyncNow) != 1 {
		t.Fatal("opening the page must have asked for a check-in")
	}
}

func TestCloudPage_UnregisteredTillAsksForNothing(t *testing.T) {
	resetKickFloor(t)
	mux, d := newCloudConnectMux(t)
	d.CloudSyncNow = make(chan struct{}, 1)
	if rec := getCloudPage(mux, &mgrUser); rec.Code != http.StatusOK {
		t.Fatalf("GET /cloud = %d", rec.Code)
	}
	if len(d.CloudSyncNow) != 0 {
		t.Fatal("a till with no cloud credentials has nothing to check in with")
	}
}

func TestMenuCloudTile_KicksACheckinWithoutWaitingAndShowsThePlanOnTheNextView(t *testing.T) {
	resetKickFloor(t)
	mux, d := newMenuPageTestDeps(t, []common.MenuItem{{Href: "/inventory", Label: "nav.inventory"}})
	newRegisteredTill(t, d)
	d.CloudSyncNow = make(chan struct{}, 1)
	start := time.Now()
	body := getMenuWith(t, mux, d, "manager")
	if time.Since(start) > 2*time.Second {
		t.Fatal("the menu must never wait for the cloud")
	}
	if !strings.Contains(body, "Start your free trial") || len(d.CloudSyncNow) != 1 {
		t.Fatalf("first view: want the pitch and one kicked check-in (kicks=%d)", len(d.CloudSyncNow))
	}
	<-d.CloudSyncNow
	seedEntitlement(t, d, subscriptionSeed("active-fresh")) // the answered check-in landed
	if body = getMenuWith(t, mux, d, "manager"); !strings.Contains(body, "Your plan: Shop") {
		t.Fatalf("next view must show the granted plan:\n%s", body)
	}
}

// Review 1220 S1: every answer of POST /api/enrol/claim-email is a 200 (htmx
// swaps the sentence in), so the page cannot tell a sent link from an error
// by the status. Only the sent answer carries X-UT-Claim-Sent; the page
// locks the button for a minute on that header alone.
func TestClaimEmail_OnlyTheSentAnswerCarriesTheSentHeader(t *testing.T) {
	mux, d := newCloudConnectMux(t)
	newClaimCloud(t, d, 0)
	rec := postForm(mux, "/api/enrol/claim-email", url.Values{"accept_terms": {"on"}, "email": {"owner@example.com"}}, &mgrUser)
	if rec.Header().Get("X-UT-Claim-Sent") != "1" {
		t.Fatalf("sent answer: header %q, want 1 (body %s)", rec.Header().Get("X-UT-Claim-Sent"), rec.Body.String())
	}
	cases := []struct {
		name   string
		status int
		form   url.Values
		user   *auth.User
	}{
		{"terms not ticked", 0, url.Values{"email": {"owner@example.com"}}, &mgrUser},
		{"address the server refuses", 0, url.Values{"accept_terms": {"on"}, "email": {"name@shop"}}, &mgrUser},
		{"PIN prompt", 0, url.Values{"accept_terms": {"on"}, "email": {"owner@example.com"}}, &cashUser},
		{"409 already claimed", 409, url.Values{"accept_terms": {"on"}, "email": {"owner@example.com"}}, &mgrUser},
		{"429 rate limited", 429, url.Values{"accept_terms": {"on"}, "email": {"owner@example.com"}}, &mgrUser},
		{"503 mail down", 503, url.Values{"accept_terms": {"on"}, "email": {"owner@example.com"}}, &mgrUser},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mux, d := newCloudConnectMux(t)
			newClaimCloud(t, d, tc.status)
			rec := postForm(mux, "/api/enrol/claim-email", tc.form, tc.user)
			if rec.Header().Get("X-UT-Claim-Sent") != "" || strings.Contains(rec.Body.String(), "cloud-email-sent") {
				t.Fatalf("an error answer carries the sent marker: header %q body %s", rec.Header().Get("X-UT-Claim-Sent"), rec.Body.String())
			}
		})
	}
}

// --- A shop that already has an owner (tablet, 2026-12-21) -----------------

// seedClaimed writes the cloud's last word on whether the store has an owner,
// as a check-in does (entitlement.KeyStoreClaimed).
func seedClaimed(t *testing.T, d *common.Deps, claimed string) {
	t.Helper()
	if err := d.Settings.Set(context.Background(), entitlement.KeyStoreClaimed, claimed); err != nil {
		t.Fatal(err)
	}
}

// The tablet's shop was claimed but on Local: /cloud showed the email box and
// Start free trial, which can only end in the cloud's 409. A claimed shop is
// sent to its plan (Tills & devices > Shop and sync > Your plan), where Renew or
// change plan opens the plans of this shop.
func TestCloudPage_ClaimedShopOnLocalIsSentToItsPlanNotTheEmailBox(t *testing.T) {
	for _, state := range []string{"free", "lapsed"} {
		t.Run(state, func(t *testing.T) {
			mux, d := newCloudConnectMux(t)
			seedEntitlement(t, d, subscriptionSeed(state))
			seedClaimed(t, d, "true")
			rec := getCloudPage(mux, &mgrUser)
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings#subscription" {
				t.Fatalf("claimed %s GET /cloud = %d Location %q, want 303 /settings#subscription", state, rec.Code, rec.Header().Get("Location"))
			}
			if body := rec.Body.String(); strings.Contains(body, "Start free trial") || strings.Contains(body, `name="email"`) {
				t.Fatalf("a claimed shop must not get the email box or the trial button:\n%s", body)
			}
		})
	}
}

func TestCloudPage_ShopTheCloudSaysIsUnclaimedStillSeesThePitch(t *testing.T) {
	mux, d := newCloudConnectMux(t)
	seedEntitlement(t, d, subscriptionSeed("lapsed"))
	seedClaimed(t, d, "false")
	if rec := getCloudPage(mux, &mgrUser); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Start free trial") {
		t.Fatalf("unclaimed GET /cloud = %d, want the pitch", rec.Code)
	}
}

func TestMenuCloudTile_ClaimedShopOnLocalShowsItsPlanNotTheTrialPitch(t *testing.T) {
	mux, d := newMenuPageTestDeps(t, []common.MenuItem{{Href: "/inventory", Label: "nav.inventory"}})
	seedEntitlement(t, d, subscriptionSeed("free"))
	seedClaimed(t, d, "true")
	body := getMenuWith(t, mux, d, "manager")
	for _, want := range []string{`data-testid="menu-cloud-tile"`, `href="/settings#subscription"`, "Your plan: Local (free)", "See your plan"} {
		if !strings.Contains(body, want) {
			t.Fatalf("claimed till menu missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "Start your free trial") || strings.Contains(body, `href="/cloud"`) {
		t.Fatalf("a claimed shop must not be pitched the claim page:\n%s", body)
	}
}

func TestMenuCloudTile_ClaimedShopOnIOSHasNoPurchaseVerb(t *testing.T) {
	withPlanPurchasePlatform(t, "ios")
	mux, d := newMenuPageTestDeps(t, nil)
	seedClaimed(t, d, "true")
	body := getMenuWith(t, mux, d, "manager")
	tile := menuCloudTileHTML(t, body)
	if !strings.Contains(tile, "Plan details") || strings.Contains(tile, "trial") || strings.Contains(tile, `href="/cloud"`) {
		t.Fatalf("iOS claimed tile must say Plan details, no trial:\n%s", tile)
	}
}

// menuCloudTileHTML is the cloud tile's own markup in a /menu body.
func menuCloudTileHTML(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, `<a class="menu-tile menu-tile-cloud`)
	if i < 0 {
		t.Fatalf("no cloud tile:\n%s", body)
	}
	j := strings.Index(body[i:], "</a>")
	if j < 0 {
		t.Fatalf("cloud tile not closed:\n%s", body[i:])
	}
	return body[i : i+j]
}

// A lapsed or unconfirmed paid plan keeps its own name on the tile, as the
// card it opens does ("Shop · ended"); only a free shop reads Local.
func TestMenuCloudTile_ClaimedShopWithALapsedPlanNamesThatPlan(t *testing.T) {
	for _, state := range []string{"lapsed", "stale"} {
		t.Run(state, func(t *testing.T) {
			mux, d := newMenuPageTestDeps(t, nil)
			seedEntitlement(t, d, subscriptionSeed(state))
			seedClaimed(t, d, "true")
			tile := menuCloudTileHTML(t, getMenuWith(t, mux, d, "manager"))
			if !strings.Contains(tile, "Your plan: Shop") || !strings.Contains(tile, `href="/settings#subscription"`) {
				t.Fatalf("claimed %s tile = %s, want Your plan: Shop to the plan card", state, tile)
			}
		})
	}
}

// A joined till never had the email box: it keeps its "the main till connects
// the shop" note even when the relayed flag says the shop has an owner.
func TestCloudPageGoesToPlan_JoinedTillOfAClaimedShopKeepsItsNote(t *testing.T) {
	cases := []struct {
		paid, claimed, viaMain, want bool
	}{
		{paid: true, want: true},
		{claimed: true, want: true},
		{claimed: true, viaMain: true, want: false},
		{paid: true, viaMain: true, want: true}, // as before: a paid shop never sees the page
		{want: false},
	}
	for _, c := range cases {
		if got := cloudPageGoesToPlan(c.paid, c.claimed, c.viaMain); got != c.want {
			t.Errorf("cloudPageGoesToPlan(paid=%v, claimed=%v, viaMain=%v) = %v, want %v", c.paid, c.claimed, c.viaMain, got, c.want)
		}
	}
}

// The cloud's 409 is its word that the shop has an owner: the till keeps it,
// so the next open goes to the plan, not back to the email box.
func TestClaimEmail_409TeachesTheTillTheShopHasAnOwner(t *testing.T) {
	mux, d := newCloudConnectMux(t)
	newClaimCloud(t, d, http.StatusConflict)
	postForm(mux, "/api/enrol/claim-email", url.Values{"accept_terms": {"on"}, "email": {"owner@example.com"}}, &mgrUser)
	if claimed, known := entitlement.StoreClaimed(context.Background(), d.Settings); !known || !claimed {
		t.Fatalf("after a 409 StoreClaimed = %v (known %v), want true", claimed, known)
	}
	if rec := getCloudPage(mux, &mgrUser); rec.Code != http.StatusSeeOther {
		t.Fatalf("GET /cloud after a 409 = %d, want 303 to the plan", rec.Code)
	}
}
