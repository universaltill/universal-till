package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/settings"
)

// Self-order kiosk mode (ADR-0020): setting display.mode=self_order sends
// "/" to the kiosk landing page for any authenticated visitor. Mirrors
// TestBackofficeModeRedirectsHome.
func TestSelfOrderModeRedirectsHome(t *testing.T) {
	chdirRoot(t)
	t.Setenv("UT_AUTH", "off")
	db := openPagesTestDB(t)
	defer db.Close()
	seedForPages(t, db)

	i18n, err := config.NewI18n(filepath.Join("web", "locales"), "en")
	if err != nil {
		t.Fatalf("i18n: %v", err)
	}
	httpx.InitI18n(i18n, "en")

	cfg := &config.Config{Theme: "default"}
	state := common.LoadState(t.Context(), settings.NewStore(db), cfg)
	dp := &common.Deps{Cfg: cfg, Db: db, State: state,
		Menu: []common.MenuItem{}, Settings: settings.NewStore(db)}
	mux := http.NewServeMux()
	registerIndex(mux, dp)
	registerSettings(mux, dp)
	registerSelfOrder(mux, dp)

	home := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		return rec
	}
	if rec := home(); rec.Code != http.StatusOK {
		t.Fatalf("register profile home = %d, want 200 sale screen", rec.Code)
	}

	form := strings.NewReader("mode=self_order")
	req := httptest.NewRequest(http.MethodPost, "/api/settings/display-mode", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("set self_order: %d %s", rec.Code, rec.Body.String())
	}

	if rec := home(); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/self-order" {
		t.Fatalf("self_order home = %d → %q, want 303 → /self-order", rec.Code, rec.Header().Get("Location"))
	}

	// The kiosk landing page itself renders.
	kioskRec := httptest.NewRecorder()
	mux.ServeHTTP(kioskRec, httptest.NewRequest(http.MethodGet, "/self-order", nil))
	if kioskRec.Code != http.StatusOK {
		t.Fatalf("kiosk landing = %d: %s", kioskRec.Code, kioskRec.Body.String())
	}
	body := kioskRec.Body.String()
	for _, want := range []string{"Welcome!", "Tap to start"} {
		if !strings.Contains(body, want) {
			t.Fatalf("kiosk landing missing %q", want)
		}
	}

	// Back to register: the sale screen returns.
	req = httptest.NewRequest(http.MethodPost, "/api/settings/display-mode", strings.NewReader("mode=register"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("set register: %d", rec.Code)
	}
	if rec := home(); rec.Code != http.StatusOK {
		t.Fatalf("register-again home = %d, want 200", rec.Code)
	}
}

// Unlike backoffice mode (which only redirects an already-manager session),
// self-order mode redirects EVERY authenticated session, including a plain
// cashier — a kiosk isn't meant to show the cashier screen to anyone by
// default once it's in self-order mode.
func TestSelfOrderModeRedirectsEverySession(t *testing.T) {
	chdirRoot(t)
	db := openPagesTestDB(t)
	defer db.Close()
	seedForPages(t, db)

	i18n, err := config.NewI18n(filepath.Join("web", "locales"), "en")
	if err != nil {
		t.Fatalf("i18n: %v", err)
	}
	httpx.InitI18n(i18n, "en")

	cfg := &config.Config{Theme: "default"}
	state := common.LoadState(t.Context(), settings.NewStore(db), cfg)
	// AuthSvc (ut-docs#710): display-mode is now canPerform()-gated, which
	// queries role_permissions for real via AuthSvc.Can() — seedForPages
	// already seeds it (manager/admin/super_admin granted "settings").
	dp := &common.Deps{Cfg: cfg, Db: db, State: state,
		Menu: []common.MenuItem{}, Settings: settings.NewStore(db), AuthSvc: auth.NewService(db)}
	mux := http.NewServeMux()
	registerIndex(mux, dp)
	registerSettings(mux, dp)
	registerSelfOrder(mux, dp)

	mgr := &auth.User{ID: "mgr-1", Role: "manager"}
	setRec := httptest.NewRecorder()
	setReq := auth.WithUser(httptest.NewRequest(http.MethodPost, "/api/settings/display-mode", strings.NewReader("mode=self_order")), *mgr)
	setReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(setRec, setReq)
	if setRec.Code != http.StatusNoContent {
		t.Fatalf("manager set self_order mode: %d %s", setRec.Code, setRec.Body.String())
	}

	home := func(u *auth.User) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if u != nil {
			req = auth.WithUser(req, *u)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	if rec := home(mgr); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/self-order" {
		t.Fatalf("manager home = %d → %q, want 303 → /self-order", rec.Code, rec.Header().Get("Location"))
	}
	cashier := &auth.User{ID: "cashier-1", Role: "cashier"}
	if rec := home(cashier); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/self-order" {
		t.Fatalf("cashier home on a self_order-mode till = %d → %q, want 303 → /self-order (unlike backoffice mode)", rec.Code, rec.Header().Get("Location"))
	}
}

// Setting display.mode=self_order is manager/admin gated, same as backoffice.
func TestDisplayModeSelfOrderRequiresManagerRole(t *testing.T) {
	chdirRoot(t)
	db := openPagesTestDB(t)
	defer db.Close()
	seedForPages(t, db)

	cfg := &config.Config{Theme: "default"}
	state := common.LoadState(t.Context(), settings.NewStore(db), cfg)
	// AuthSvc (ut-docs#710): see the comment in
	// TestSelfOrderModeRedirectsEverySession above.
	dp := &common.Deps{Cfg: cfg, Db: db, State: state,
		Menu: []common.MenuItem{}, Settings: settings.NewStore(db), AuthSvc: auth.NewService(db)}
	mux := http.NewServeMux()
	registerSettings(mux, dp)

	req := httptest.NewRequest(http.MethodPost, "/api/settings/display-mode", strings.NewReader("mode=self_order"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = auth.WithUser(req, auth.User{ID: "cashier-1", Role: "cashier"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	// ut-docs#865: elevation prompt, not a flat 403.
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "elevation-dialog") {
		t.Fatalf("cashier setting self_order mode = %d body=%s, want 200 with the elevation prompt", rec.Code, rec.Body.String())
	}
}

// The kiosk landing page itself is auth-exempt (internal/auth/middleware.go)
// and must render for a request with NO session at all — a real anonymous
// customer, not just an authenticated one who happened to get redirected.
func TestSelfOrderPage_ServesAnonymousRequest(t *testing.T) {
	chdirRoot(t)
	db := openPagesTestDB(t)
	defer db.Close()
	seedForPages(t, db)

	i18n, err := config.NewI18n(filepath.Join("web", "locales"), "en")
	if err != nil {
		t.Fatalf("i18n: %v", err)
	}
	httpx.InitI18n(i18n, "en")

	cfg := &config.Config{Theme: "default", StoreName: "Task Runner Cafe"}
	state := common.LoadState(t.Context(), settings.NewStore(db), cfg)
	dp := &common.Deps{Cfg: cfg, Db: db, State: state,
		Menu: []common.MenuItem{}, Settings: settings.NewStore(db)}

	mux := http.NewServeMux()
	registerSelfOrder(mux, dp)
	authSvc := auth.NewService(db)
	h := auth.Middleware(mux, authSvc)

	// No cookie, no auth.WithUser — a genuinely anonymous request through
	// the real middleware, not a bare mux.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/self-order", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("anonymous /self-order = %d, want 200 (must be auth-exempt)", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Task Runner Cafe") {
		t.Errorf("kiosk landing missing shop name: %s", rec.Body.String())
	}
}

// ut-docs#208: the kiosk start screen has no way back to till settings
// today — a direct gap against universal-till/CLAUDE.md's offline-first
// "Status/lock/exit must always be reachable" rule. A discreet exit
// control must be present, linking to the existing /login flow (reusing
// the existing PIN-auth mechanism, not a new one).
func TestSelfOrderPage_HasPinGatedExitLink(t *testing.T) {
	chdirRoot(t)
	db := openPagesTestDB(t)
	defer db.Close()
	seedForPages(t, db)

	i18n, err := config.NewI18n(filepath.Join("web", "locales"), "en")
	if err != nil {
		t.Fatalf("i18n: %v", err)
	}
	httpx.InitI18n(i18n, "en")

	cfg := &config.Config{Theme: "default"}
	state := common.LoadState(t.Context(), settings.NewStore(db), cfg)
	dp := &common.Deps{Cfg: cfg, Db: db, State: state,
		Menu: []common.MenuItem{}, Settings: settings.NewStore(db)}
	mux := http.NewServeMux()
	registerSelfOrder(mux, dp)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/self-order", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /self-order = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `href="/login?next=kiosk"`) {
		t.Fatalf("self-order landing missing an exit link to /login?next=kiosk: %s", body)
	}
	if !strings.Contains(body, "selforder-exit") {
		t.Fatalf("self-order landing missing the discreet exit affordance styling: %s", body)
	}
}

// ut-docs#208 review finding: the markup-presence tests above prove the
// link exists, not that using it actually works — and on a self_order-mode
// till it didn't: "/" (what a bare /login redirects to on success)
// unconditionally bounces every session back to /self-order
// (registerIndex, and TestSelfOrderModeRedirectsEverySession above), so a
// manager who followed the exit link and entered a valid PIN landed right
// back on the anonymous kiosk screen, never reaching till settings. This
// drives the real round trip against a fully-migrated DB (real sessions
// table, real auth.Service) and asserts the actual acceptance criteria:
// valid PIN reaches the gated till surface, invalid PIN grants nothing.
func TestSelfOrderExit_PinLoginReachesTillSettingsNotKioskLoop(t *testing.T) {
	dp, d := setupSelfOrderShopDeps(t)
	if _, err := d.DB.Exec(`INSERT INTO settings(key, value) VALUES ('display.mode', 'self_order')`); err != nil {
		t.Fatal(err)
	}
	svc := auth.NewService(d.DB)
	mgrID, err := svc.Repo().CreateUser(t.Context(), "mgr", "Manager", "manager")
	if err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPIN("4321")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Repo().SetUserPIN(t.Context(), mgrID, hash); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	registerIndex(mux, dp)
	registerSettings(mux, dp)
	registerSelfOrder(mux, dp)
	registerSelfOrderShop(mux, dp)
	registerAuth(mux, dp, svc)
	h := auth.Middleware(mux, svc)

	// The exit link itself: GET /self-order/shop (covers browse/cart/
	// checkout) must point at /login?next=kiosk.
	kioskRec := httptest.NewRecorder()
	h.ServeHTTP(kioskRec, httptest.NewRequest(http.MethodGet, "/self-order/shop", nil))
	if !strings.Contains(kioskRec.Body.String(), `href="/login?next=kiosk"`) {
		t.Fatalf("kiosk shop screen exit link: %s", kioskRec.Body.String())
	}

	// An invalid PIN is rejected — no session cookie, no access granted.
	badRec := httptest.NewRecorder()
	badReq := httptest.NewRequest(http.MethodPost, "/api/auth/login",
		strings.NewReader(url.Values{"pin": {"0000"}, "next": {"kiosk"}}.Encode()))
	badReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusOK {
		t.Fatalf("invalid PIN: code=%d", badRec.Code)
	}
	for _, c := range badRec.Result().Cookies() {
		if c.Name == auth.CookieName && c.Value != "" {
			t.Fatalf("invalid PIN must not set a session cookie, got %q", c.Value)
		}
	}

	// A valid manager PIN via the kiosk exit must land on a real till
	// surface — NOT loop back to /self-order. Since ut-docs#3136 that
	// login also puts the till back into normal till mode, so the
	// destination is the sale screen; Settings stays reachable from there.
	okRec := httptest.NewRecorder()
	okReq := httptest.NewRequest(http.MethodPost, "/api/auth/login",
		strings.NewReader(url.Values{"pin": {"4321"}, "next": {"kiosk"}}.Encode()))
	okReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusSeeOther {
		t.Fatalf("valid PIN: code=%d body=%s", okRec.Code, okRec.Body.String())
	}
	if loc := okRec.Header().Get("Location"); loc != "/" {
		t.Fatalf("valid PIN via kiosk exit redirected to %q, want / (normal till mode, ut-docs#3136)", loc)
	}
	var cookie *http.Cookie
	for _, c := range okRec.Result().Cookies() {
		if c.Name == auth.CookieName {
			cookie = c
		}
	}
	if cookie == nil || cookie.Value == "" {
		t.Fatal("valid PIN did not set a session cookie")
	}
	if u, ok := svc.Resolve(t.Context(), cookie.Value); !ok || u.ID != mgrID {
		t.Fatalf("session cookie does not resolve to the manager: %+v ok=%v", u, ok)
	}

	// Following the redirect: /settings itself must actually render for
	// that session (not itself bounce back into /self-order).
	settingsRec := httptest.NewRecorder()
	settingsReq := httptest.NewRequest(http.MethodGet, "/settings", nil)
	settingsReq.AddCookie(cookie)
	h.ServeHTTP(settingsRec, settingsReq)
	if settingsRec.Code != http.StatusOK {
		t.Fatalf("GET /settings with the new session = %d: %s", settingsRec.Code, settingsRec.Body.String())
	}
}

// ut-docs#1253: a customer at the self-order kiosk who taps the lock icon
// must always be met with a fresh PIN prompt, never walked straight into
// Settings — even when the browser this kiosk is running in still carries a
// perfectly valid session cookie. That's the real-world case: entering
// self-order mode (display.mode=self_order) never logs the till out, it
// only changes what "/" redirects to (TestSelfOrderModeRedirectsEverySession
// above) — so a staff member who put the till into kiosk mode without first
// logging out left this exact live session sitting in that browser. Before
// the fix, GET /login's own "already authenticated? skip the form" shortcut
// (meant for a plain register re-visiting /login) applied identically to
// next=kiosk, so the exit link's PIN gate was a no-op for as long as that
// staff session stayed alive — reported live on a real kiosk (ut-docs#1253).
func TestSelfOrderExit_ExistingSessionCookieStillRequiresPIN(t *testing.T) {
	dp, d := setupSelfOrderShopDeps(t)
	if _, err := d.DB.Exec(`INSERT INTO settings(key, value) VALUES ('display.mode', 'self_order')`); err != nil {
		t.Fatal(err)
	}
	svc := auth.NewService(d.DB)
	cashierID, err := svc.Repo().CreateUser(t.Context(), "cash", "Cashier", "cashier")
	if err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPIN("1234")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Repo().SetUserPIN(t.Context(), cashierID, hash); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	registerIndex(mux, dp)
	registerSettings(mux, dp)
	registerSelfOrder(mux, dp)
	registerSelfOrderShop(mux, dp)
	registerAuth(mux, dp, svc)
	h := auth.Middleware(mux, svc)

	// Mint a real, still-valid session the till's own browser is carrying —
	// e.g. left over from whoever put the till into self-order mode, never
	// having logged out. Not via the kiosk exit itself: this stands in for
	// any pre-existing session, exactly as a customer would find it.
	loginRec := httptest.NewRecorder()
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login",
		strings.NewReader(url.Values{"pin": {"1234"}}.Encode()))
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.ServeHTTP(loginRec, loginReq)
	var cookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == auth.CookieName {
			cookie = c
		}
	}
	if cookie == nil || cookie.Value == "" {
		t.Fatal("setup: cashier login did not set a session cookie")
	}
	if _, ok := svc.Resolve(t.Context(), cookie.Value); !ok {
		t.Fatal("setup: session cookie does not resolve")
	}

	// The exploit path: same browser (same cookie) follows the kiosk's own
	// exit link.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/login?next=kiosk", nil)
	req.AddCookie(cookie)
	h.ServeHTTP(rec, req)

	if rec.Code == http.StatusSeeOther {
		t.Fatalf("existing session cookie let /login?next=kiosk skip straight to %q with no PIN prompt — must render the PIN form instead", rec.Header().Get("Location"))
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /login?next=kiosk with an existing session = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `action="/api/auth/login"`) {
		t.Fatalf("expected the PIN entry form, got: %s", rec.Body.String())
	}

	// And the PIN form that IS rendered must still actually require a PIN,
	// and a manager's one (ut-docs#8613, ADR-0251 section 2): the cashier's
	// own PIN, re-entered with next=kiosk as the template does, is refused
	// and the till stays a kiosk, even though this browser still carries the
	// cashier's earlier session.
	postLogin := func(pin string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login",
			strings.NewReader(url.Values{"pin": {pin}, "next": {"kiosk"}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(cookie)
		h.ServeHTTP(rec, req)
		return rec
	}
	refused := postLogin("1234")
	if refused.Code != http.StatusOK || !strings.Contains(refused.Body.String(), `action="/api/auth/login"`) {
		t.Fatalf("cashier PIN re-entry via the kiosk exit = %d → %q, want the keypad again (200)", refused.Code, refused.Header().Get("Location"))
	}
	for _, c := range refused.Result().Cookies() {
		if c.Name == auth.CookieName && c.Value != "" {
			t.Fatal("a refused kiosk exit set a session cookie")
		}
	}
	if mode, _, _ := dp.Settings.Get(t.Context(), "display.mode"); mode != "self_order" {
		t.Fatalf("display.mode = %q after a cashier PIN at the kiosk exit, want self_order", mode)
	}

	// A manager's PIN leaves kiosk mode and lands on the sale screen
	// (ut-docs#3136), with a real session that may open Settings.
	mgrID, err := svc.Repo().CreateUser(t.Context(), "mgr", "Manager", "manager")
	if err != nil {
		t.Fatal(err)
	}
	mgrHash, err := auth.HashPIN("4321")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Repo().SetUserPIN(t.Context(), mgrID, mgrHash); err != nil {
		t.Fatal(err)
	}
	postRec := postLogin("4321")
	if postRec.Code != http.StatusSeeOther || postRec.Header().Get("Location") != "/" {
		t.Fatalf("manager PIN via the kiosk exit = %d → %q, want 303 → /", postRec.Code, postRec.Header().Get("Location"))
	}
	settingsRec := httptest.NewRecorder()
	settingsReq := httptest.NewRequest(http.MethodGet, "/settings", nil)
	var freshCookie *http.Cookie
	for _, c := range postRec.Result().Cookies() {
		if c.Name == auth.CookieName {
			freshCookie = c
		}
	}
	if freshCookie == nil {
		t.Fatal("the manager PIN via the kiosk exit did not set a fresh session cookie")
	}
	settingsReq.AddCookie(freshCookie)
	h.ServeHTTP(settingsRec, settingsReq)
	if settingsRec.Code != http.StatusOK {
		t.Fatalf("GET /settings with the manager session = %d, want 200: %s", settingsRec.Code, settingsRec.Body.String())
	}
}

// Regression guard for the convenience path this fix deliberately preserves
// (review finding on ut-docs#1253): a plain register — NOT the self-order
// kiosk — revisiting /login with a still-valid session must keep skipping
// straight past the PIN form. Only next=="kiosk" gets the always-prompt
// treatment; nothing else should.
func TestLogin_ExistingSessionStillSkipsFormWhenNotKioskExit(t *testing.T) {
	dp, d := setupSelfOrderShopDeps(t)
	svc := auth.NewService(d.DB)
	cashierID, err := svc.Repo().CreateUser(t.Context(), "cash2", "Cashier Two", "cashier")
	if err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPIN("5678")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Repo().SetUserPIN(t.Context(), cashierID, hash); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	registerIndex(mux, dp)
	registerSettings(mux, dp)
	registerSelfOrder(mux, dp)
	registerSelfOrderShop(mux, dp)
	registerAuth(mux, dp, svc)
	h := auth.Middleware(mux, svc)

	loginRec := httptest.NewRecorder()
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login",
		strings.NewReader(url.Values{"pin": {"5678"}}.Encode()))
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.ServeHTTP(loginRec, loginReq)
	var cookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == auth.CookieName {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("setup: login did not set a session cookie")
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/login", nil)
	req.AddCookie(cookie)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("bare /login with an existing session = %d → %q, want 303 → / (unchanged convenience path)", rec.Code, rec.Header().Get("Location"))
	}
}

// ut-docs#1259 (follow-up from the #1253 review, finding 1): switching a
// till into self-order mode must revoke the acting session, not just
// reroute "/" — the #1253 fix only closed the tap-through kiosk-UI path
// (every self-order template's own /login?next=kiosk exit); it explicitly
// did not close a browser that keeps typing/navigating directly (no
// chrome-less kiosk lockdown, or a desktop till's OS chrome), which is what
// this ticket is about. Drives the real round trip: a manager logs in for
// real, switches the till into self_order mode with that session, and the
// same cookie must no longer reach any authenticated page — server-side,
// not just "/" redirecting it away.
func TestSelfOrderMode_RevokesActingSessionOnEntry(t *testing.T) {
	dp, d := setupSelfOrderShopDeps(t)
	svc := auth.NewService(d.DB)
	mgrID, err := svc.Repo().CreateUser(t.Context(), "mgr2", "Manager Two", "manager")
	if err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPIN("9999")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Repo().SetUserPIN(t.Context(), mgrID, hash); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	registerIndex(mux, dp)
	registerSettings(mux, dp)
	registerSelfOrder(mux, dp)
	registerSelfOrderShop(mux, dp)
	registerAuth(mux, dp, svc)
	// Same seam pages.Init wires in production (ut-docs#1259 review finding:
	// without it, an anonymous "/" on a self-order-mode till 303s to /login,
	// stranding every kiosk launcher — none of which open /self-order
	// directly — on the staff PIN keypad instead of the kiosk landing).
	svc.SetAnonymousRootRedirect(func(ctx context.Context) string {
		if mode, _, _ := dp.Settings.Get(ctx, "display.mode"); mode == "self_order" {
			return "/self-order"
		}
		return ""
	})
	h := auth.Middleware(mux, svc)

	// A real manager session, exactly as the till running it would carry.
	loginRec := httptest.NewRecorder()
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login",
		strings.NewReader(url.Values{"pin": {"9999"}}.Encode()))
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.ServeHTTP(loginRec, loginReq)
	var cookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == auth.CookieName {
			cookie = c
		}
	}
	if cookie == nil || cookie.Value == "" {
		t.Fatal("setup: manager login did not set a session cookie")
	}

	// That same session switches the till into self_order mode.
	setRec := httptest.NewRecorder()
	setReq := httptest.NewRequest(http.MethodPost, "/api/settings/display-mode", strings.NewReader("mode=self_order"))
	setReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	setReq.AddCookie(cookie)
	h.ServeHTTP(setRec, setReq)
	if setRec.Code != http.StatusNoContent {
		t.Fatalf("manager set self_order mode: %d %s", setRec.Code, setRec.Body.String())
	}

	// The response itself must clear the cookie (MaxAge<0) — the browser
	// genuinely goes anonymous, it isn't left holding a token that merely
	// stopped resolving server-side.
	var cleared *http.Cookie
	for _, c := range setRec.Result().Cookies() {
		if c.Name == auth.CookieName {
			cleared = c
		}
	}
	if cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("switching to self_order must clear the session cookie in the response, got %+v", cleared)
	}

	// Server-side: the token behind the OLD cookie must no longer resolve at
	// all — this is the actual security property (#1253's own review
	// finding said a stale MANAGER session could still mutate settings with
	// zero PIN via checkOrElevate's canPerform fast-path).
	if _, ok := svc.Resolve(t.Context(), cookie.Value); ok {
		t.Fatal("session token must be revoked server-side once the till enters self_order mode")
	}

	// And concretely: the same old cookie can no longer reach /settings
	// directly (not via the kiosk UI at all — typed straight into a URL
	// bar, the exact gap #1253's review left open).
	settingsRec := httptest.NewRecorder()
	settingsReq := httptest.NewRequest(http.MethodGet, "/settings", nil)
	settingsReq.AddCookie(cookie)
	h.ServeHTTP(settingsRec, settingsReq)
	if settingsRec.Code == http.StatusOK {
		t.Fatalf("GET /settings with the old (pre-self_order) cookie = 200, want it rejected once the till is in self_order mode: %s", settingsRec.Body.String())
	}

	// ut-docs#1259 review finding (blocking): the landing destination
	// itself. Every real kiosk launcher (unitill-kiosk-launch.sh,
	// desktop.go, MainActivity.kt) opens "/", not /self-order — so once the
	// acting session is revoked, "/" must land on the kiosk, not the login
	// keypad, or the switch that was supposed to show the kiosk instead
	// strands the operator (and, after a reboot, any real customer) on the
	// staff PIN form.
	rootWithOldCookie := httptest.NewRecorder()
	rootReq := httptest.NewRequest(http.MethodGet, "/", nil)
	rootReq.AddCookie(cookie)
	h.ServeHTTP(rootWithOldCookie, rootReq)
	if rootWithOldCookie.Code != http.StatusSeeOther || rootWithOldCookie.Header().Get("Location") != "/self-order" {
		t.Fatalf("GET / with the revoked cookie = %d → %q, want 303 → /self-order (not /login)", rootWithOldCookie.Code, rootWithOldCookie.Header().Get("Location"))
	}

	// And the reboot case: a genuinely anonymous request (no cookie at
	// all — what a freshly-restarted kiosk device sends) must also land on
	// the kiosk, not be stuck on the keypad forever with no way to reach
	// the customer-facing screen at all.
	rootAnon := httptest.NewRecorder()
	h.ServeHTTP(rootAnon, httptest.NewRequest(http.MethodGet, "/", nil))
	if rootAnon.Code != http.StatusSeeOther || rootAnon.Header().Get("Location") != "/self-order" {
		t.Fatalf("anonymous GET / on a self_order-mode till = %d → %q, want 303 → /self-order", rootAnon.Code, rootAnon.Header().Get("Location"))
	}
}

// ut-docs#1301 (ut-docs#1259 review finding NB-2, decided): only the ACTING
// browser's session is revoked when a till enters self_order mode — a second
// manager already signed in on another device against this same till keeps a
// valid session and can still reach /settings. #1301's own grooming pass
// recommended the opposite (revoke every session on the till) under the
// standing security-first rule, with an explicit escape hatch: keep (a) if
// design turns up a concrete technical reason, noted on the issue. Two
// verifiable reasons pinned here: (1) auth.Middleware's /self-order,
// /api/self-order/* exemption is unconditional, not gated on display.mode —
// this switch doesn't grant an anonymous LAN client anything it couldn't
// already reach; (2) any forgotten session is already time-bounded by the
// idle-lock default (10 minutes), independent of this till's display mode.
// Neither changes for a session on a different device before vs. after this
// switch, so revoking it too would cost real UX (kicking a manager off their
// own laptop) without closing a gap this change actually introduced. See
// docs/code-reviews/2026-08-30-self-order-mode-revoke-session.md's NB-2
// discussion, the handler comment above, and the decision comment on
// ut-docs#1301 for the full record.
func TestSelfOrderMode_DoesNotRevokeOtherSessionsOnTheTill(t *testing.T) {
	dp, d := setupSelfOrderShopDeps(t)
	svc := auth.NewService(d.DB)
	actingID, err := svc.Repo().CreateUser(t.Context(), "mgr-acting", "Manager Acting", "manager")
	if err != nil {
		t.Fatal(err)
	}
	if hash, err := auth.HashPIN("1111"); err != nil {
		t.Fatal(err)
	} else if err := svc.Repo().SetUserPIN(t.Context(), actingID, hash); err != nil {
		t.Fatal(err)
	}
	otherID, err := svc.Repo().CreateUser(t.Context(), "mgr-other", "Manager Other", "manager")
	if err != nil {
		t.Fatal(err)
	}
	if hash, err := auth.HashPIN("2222"); err != nil {
		t.Fatal(err)
	} else if err := svc.Repo().SetUserPIN(t.Context(), otherID, hash); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	registerIndex(mux, dp)
	registerSettings(mux, dp)
	registerSelfOrder(mux, dp)
	registerSelfOrderShop(mux, dp)
	registerAuth(mux, dp, svc)
	svc.SetAnonymousRootRedirect(func(ctx context.Context) string {
		if mode, _, _ := dp.Settings.Get(ctx, "display.mode"); mode == "self_order" {
			return "/self-order"
		}
		return ""
	})
	h := auth.Middleware(mux, svc)

	login := func(pin string) *http.Cookie {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login",
			strings.NewReader(url.Values{"pin": {pin}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		h.ServeHTTP(rec, req)
		for _, c := range rec.Result().Cookies() {
			if c.Name == auth.CookieName {
				return c
			}
		}
		t.Fatalf("setup: login with pin %q did not set a session cookie", pin)
		return nil
	}

	// Two independent sessions on the same till — e.g. the acting browser
	// making the switch, and a manager already signed in on a second LAN
	// device pointed at this same till's server.
	actingCookie := login("1111")
	otherCookie := login("2222")

	setRec := httptest.NewRecorder()
	setReq := httptest.NewRequest(http.MethodPost, "/api/settings/display-mode", strings.NewReader("mode=self_order"))
	setReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	setReq.AddCookie(actingCookie)
	h.ServeHTTP(setRec, setReq)
	if setRec.Code != http.StatusNoContent {
		t.Fatalf("manager set self_order mode: %d %s", setRec.Code, setRec.Body.String())
	}

	// The OTHER session's token must still resolve server-side...
	if _, ok := svc.Resolve(t.Context(), otherCookie.Value); !ok {
		t.Fatal("a different device's session must survive another device switching this till into self_order mode")
	}
	// ...and concretely still reach /settings, unlike the acting cookie
	// (covered by TestSelfOrderMode_RevokesActingSessionOnEntry).
	settingsRec := httptest.NewRecorder()
	settingsReq := httptest.NewRequest(http.MethodGet, "/settings", nil)
	settingsReq.AddCookie(otherCookie)
	h.ServeHTTP(settingsRec, settingsReq)
	if settingsRec.Code != http.StatusOK {
		t.Fatalf("GET /settings with an unrelated device's still-valid cookie = %d, want 200 (unaffected by another device's self_order switch): %s", settingsRec.Code, settingsRec.Body.String())
	}
}

// ut-docs#1303 (ut-docs#1259 follow-up): the session revoke on entering
// self_order must leave its own dedicated audit entry, distinguishable from
// the display_mode_changed entry that the setting change itself already
// writes — an auditor should be able to tell "the operator's session was
// terminated" apart from "a setting was changed" without inferring it from
// display_mode_changed's payload. Mirrors TestSelfOrderMode_RevokesActingSessionOnEntry's setup.
func TestSelfOrderMode_RevokedSessionWritesDedicatedAuditEntry(t *testing.T) {
	dp, d := setupSelfOrderShopDeps(t)
	svc := auth.NewService(d.DB)
	mgrID, err := svc.Repo().CreateUser(t.Context(), "mgr3", "Manager Three", "manager")
	if err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPIN("9998")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Repo().SetUserPIN(t.Context(), mgrID, hash); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	registerIndex(mux, dp)
	registerSettings(mux, dp)
	registerSelfOrder(mux, dp)
	registerSelfOrderShop(mux, dp)
	registerAuth(mux, dp, svc)
	h := auth.Middleware(mux, svc)

	loginRec := httptest.NewRecorder()
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login",
		strings.NewReader(url.Values{"pin": {"9998"}}.Encode()))
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.ServeHTTP(loginRec, loginReq)
	var cookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == auth.CookieName {
			cookie = c
		}
	}
	if cookie == nil || cookie.Value == "" {
		t.Fatal("setup: manager login did not set a session cookie")
	}

	setRec := httptest.NewRecorder()
	setReq := httptest.NewRequest(http.MethodPost, "/api/settings/display-mode", strings.NewReader("mode=self_order"))
	setReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	setReq.AddCookie(cookie)
	h.ServeHTTP(setRec, setReq)
	if setRec.Code != http.StatusNoContent {
		t.Fatalf("manager set self_order mode: %d %s", setRec.Code, setRec.Body.String())
	}

	if got := auditCount(t, d.DB, "self_order_session_revoked"); got != 1 {
		t.Fatalf("self_order_session_revoked audit rows = %d, want 1 (actor %s)", got, mgrID)
	}
	if got := auditCount(t, d.DB, "display_mode_changed"); got != 1 {
		t.Fatalf("display_mode_changed audit rows = %d, want 1 — both entries must be present, not just the new one", got)
	}
}

// Regression guard: register/backoffice never revoke a session, so they must
// never write the self_order_session_revoked entry either — it's specific to
// the self_order transition, not a generic display-mode-change side effect.
func TestSetDisplayMode_BackofficeWritesNoRevokeAudit(t *testing.T) {
	dp, d := setupSelfOrderShopDeps(t)
	svc := auth.NewService(d.DB)
	mgrID, err := svc.Repo().CreateUser(t.Context(), "mgr4", "Manager Four", "manager")
	if err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPIN("9997")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Repo().SetUserPIN(t.Context(), mgrID, hash); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	registerIndex(mux, dp)
	registerSettings(mux, dp)
	registerAuth(mux, dp, svc)
	h := auth.Middleware(mux, svc)

	loginRec := httptest.NewRecorder()
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login",
		strings.NewReader(url.Values{"pin": {"9997"}}.Encode()))
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.ServeHTTP(loginRec, loginReq)
	var cookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == auth.CookieName {
			cookie = c
		}
	}
	if cookie == nil || cookie.Value == "" {
		t.Fatal("setup: manager login did not set a session cookie")
	}

	setRec := httptest.NewRecorder()
	setReq := httptest.NewRequest(http.MethodPost, "/api/settings/display-mode", strings.NewReader("mode=backoffice"))
	setReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	setReq.AddCookie(cookie)
	h.ServeHTTP(setRec, setReq)
	if setRec.Code != http.StatusNoContent {
		t.Fatalf("manager set backoffice mode: %d %s", setRec.Code, setRec.Body.String())
	}

	if got := auditCount(t, d.DB, "self_order_session_revoked"); got != 0 {
		t.Fatalf("self_order_session_revoked audit rows = %d, want 0 for a backoffice switch", got)
	}
	if got := auditCount(t, d.DB, "display_mode_changed"); got != 1 {
		t.Fatalf("display_mode_changed audit rows = %d, want 1", got)
	}
}

// Regression guard for the ordinary case: an anonymous "/" on a till that is
// NOT in self_order mode must keep going to /login exactly as before —
// SetAnonymousRootRedirect must be a narrow, opt-in exception, not a general
// change to how unauthenticated requests are handled.
func TestAnonymousRoot_StillGoesToLoginWhenNotSelfOrderMode(t *testing.T) {
	dp, d := setupSelfOrderShopDeps(t)
	svc := auth.NewService(d.DB)

	mux := http.NewServeMux()
	registerIndex(mux, dp)
	registerSettings(mux, dp)
	registerAuth(mux, dp, svc)
	svc.SetAnonymousRootRedirect(func(ctx context.Context) string {
		if mode, _, _ := dp.Settings.Get(ctx, "display.mode"); mode == "self_order" {
			return "/self-order"
		}
		return ""
	})
	h := auth.Middleware(mux, svc)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("anonymous GET / on a register-mode till = %d → %q, want 303 → /login (unchanged)", rec.Code, rec.Header().Get("Location"))
	}
}

// The other half of the same acceptance criteria: switching back to
// register mode must NOT revoke the acting session — the operator making
// that switch needs to stay signed in to keep working, and someone must be
// able to log back in normally afterward via the ordinary flow (not just
// the kiosk exit). Mirrors TestSelfOrderMode_RevokesActingSessionOnEntry.
func TestDisplayModeRegister_DoesNotRevokeActingSession(t *testing.T) {
	dp, d := setupSelfOrderShopDeps(t)
	svc := auth.NewService(d.DB)
	mgrID, err := svc.Repo().CreateUser(t.Context(), "mgr3", "Manager Three", "manager")
	if err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPIN("8888")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Repo().SetUserPIN(t.Context(), mgrID, hash); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	registerIndex(mux, dp)
	registerSettings(mux, dp)
	registerSelfOrder(mux, dp)
	registerSelfOrderShop(mux, dp)
	registerAuth(mux, dp, svc)
	h := auth.Middleware(mux, svc)

	loginRec := httptest.NewRecorder()
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login",
		strings.NewReader(url.Values{"pin": {"8888"}}.Encode()))
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.ServeHTTP(loginRec, loginReq)
	var cookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == auth.CookieName {
			cookie = c
		}
	}
	if cookie == nil || cookie.Value == "" {
		t.Fatal("setup: manager login did not set a session cookie")
	}

	setRec := httptest.NewRecorder()
	setReq := httptest.NewRequest(http.MethodPost, "/api/settings/display-mode", strings.NewReader("mode=register"))
	setReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	setReq.AddCookie(cookie)
	h.ServeHTTP(setRec, setReq)
	if setRec.Code != http.StatusNoContent {
		t.Fatalf("manager set register mode: %d %s", setRec.Code, setRec.Body.String())
	}

	if _, ok := svc.Resolve(t.Context(), cookie.Value); !ok {
		t.Fatal("switching to register mode must not revoke the acting session")
	}

	settingsRec := httptest.NewRecorder()
	settingsReq := httptest.NewRequest(http.MethodGet, "/settings", nil)
	settingsReq.AddCookie(cookie)
	h.ServeHTTP(settingsRec, settingsReq)
	if settingsRec.Code != http.StatusOK {
		t.Fatalf("GET /settings with the still-live session after switching to register = %d, want 200: %s", settingsRec.Code, settingsRec.Body.String())
	}
}
