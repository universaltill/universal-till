package pages

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/settings"
)

func newAuthTestMux(t *testing.T) (*http.ServeMux, *auth.Service, *common.Deps) {
	t.Helper()
	chdirRoot(t)
	// ut-docs#795: registerUsers' mutating handlers now render translated
	// inline messages (usersRespondError/usersRespondOK) instead of a bare
	// "/users?err=key" redirect, so this fixture needs a real translator
	// wired — same requirement newUsersTestDeps (users_page_test.go) already
	// has.
	initPagesI18n(t)
	// ut-docs#1657/#1677: openPagesTestDB now runs the real migration set,
	// which already creates users/sessions/audit_log/registers/settings/
	// roles/permission_actions/role_permissions/country_settings AND seeds
	// manager/admin/super_admin with 'user_management' granted (001_init.sql)
	// — this fixture used to hand-roll all of that (schema + seed rows +
	// its own seedCountrySettingsTable call) from scratch.
	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })
	svc := auth.NewService(db)
	store := settings.NewStore(db)
	d := &common.Deps{Db: db, Settings: store, Menu: []common.MenuItem{{Href: "/", Label: "Home"}}, AuthSvc: svc}
	t.Cleanup(d.WaitForAsyncWork) // ut-docs#4015: drain before the db.Close cleanup above (LIFO)
	mux := http.NewServeMux()
	registerAuth(mux, d, svc)
	registerUsers(mux, d, svc)
	registerSetup(mux, d, svc)
	return mux, svc, d
}

func postForm(mux *http.ServeMux, path string, form url.Values, user *auth.User) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if user != nil {
		req = auth.WithUser(req, *user)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// ut-docs#672: GET /setup's "language detected but unavailable" branch
// (setup_page.go's d.Settings.Set("setup.detected_lang_unavailable", ...))
// was only exercised, in this package, via newFullAuthDeps (a real
// Settings store). newAuthTestMux's minimal fixture leaves Settings nil,
// so a request that reaches this branch through THIS fixture panics the
// whole test binary — a real risk once ut-docs#662's OS-locale CI step
// (currently only en_GB.UTF-8, always "available") is broadened to include
// an unavailable-language locale, since any /setup-touching test here that
// doesn't explicitly mock detection via withOSLocale would then pick up
// the real CI env and hit this path for the first time.
func TestFirstBootSetupUnavailableLanguageDoesNotPanic(t *testing.T) {
	withOSLocale(t, "de_DE.UTF-8", "Europe/Berlin") // "de" isn't shipped (web/locales has ar/en/fa/tr only)
	mux, _, d := newAuthTestMux(t)

	req := httptest.NewRequest(http.MethodGet, "/setup", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /setup (de_DE, unavailable): code=%d, want 200 (no available-language redirect)", rec.Code)
	}
	if v, ok, _ := d.Settings.Get(t.Context(), "setup.detected_lang_unavailable"); !ok || v != "de" {
		t.Errorf("setup.detected_lang_unavailable = %q ok=%v, want \"de\"", v, ok)
	}
}

func TestFirstBootSetupThenLogin(t *testing.T) {
	// ut-docs#662: hermetic against the developer machine's real OS locale —
	// otherwise ut-docs#590's /setup detection redirect fires on any machine
	// with a locale set and this test never even reaches the wizard.
	withOSLocale(t, "", "")
	mux, svc, d := newAuthTestMux(t)

	// Fresh DB: /login redirects to the guided setup wizard.
	req := httptest.NewRequest(http.MethodGet, "/login", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup" {
		t.Fatalf("first-boot /login should redirect to /setup: code=%d loc=%s", rec.Code, rec.Header().Get("Location"))
	}

	// The wizard page renders and posts to /api/setup.
	req = httptest.NewRequest(http.MethodGet, "/setup", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "/api/setup") {
		t.Fatalf("first-boot wizard: code=%d", rec.Code)
	}

	// Mismatched PINs are refused.
	rec = postForm(mux, "/api/auth/setup", url.Values{"pin": {"2468"}, "pin_confirm": {"8642"}, "store_name": {"Test Shop"}}, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "/api/auth/setup") {
		t.Fatalf("mismatch should re-render setup: code=%d", rec.Code)
	}

	// Setup creates the admin, signs in, sets the session cookie.
	rec = postForm(mux, "/api/auth/setup", url.Values{"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Test Shop"}}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("setup: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var cookie string
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.CookieName {
			cookie = c.Value
		}
	}
	if cookie == "" {
		t.Fatal("setup did not set a session cookie")
	}
	if u, ok := svc.Resolve(t.Context(), cookie); !ok || u.Role != "admin" {
		t.Fatalf("setup session resolves to %+v ok=%v", u, ok)
	}

	// ut-docs#429: the bare fallback must leave the till with a real usable
	// register too, not just an admin — a fresh till with no register can't
	// open a shift (FK constraint failure) even though setup "succeeded".
	if regs, err := data.NewPOSRepo(d.Db).ListRegisters(t.Context()); err != nil || len(regs) == 0 {
		t.Fatalf("ListRegisters after first-boot setup = %+v, err=%v; want at least one register", regs, err)
	}

	// Setup is one-time: a second attempt bounces to /login untouched.
	rec = postForm(mux, "/api/auth/setup", url.Values{"pin": {"1111"}, "pin_confirm": {"1111"}, "store_name": {"Test Shop"}}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("second setup: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	if _, _, err := svc.Login(t.Context(), "1111"); err == nil {
		t.Fatal("second setup must not have set a PIN")
	}

	// The keypad login works with the admin PIN.
	rec = postForm(mux, "/api/auth/login", url.Values{"pin": {"2468"}}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("login: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// Wrong PIN re-renders the keypad (with the localized error slot).
	rec = postForm(mux, "/api/auth/login", url.Values{"pin": {"0000"}}, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "login-error") {
		t.Fatalf("bad login: code=%d", rec.Code)
	}
}

func TestUsersPagePermissions(t *testing.T) {
	mux, svc, _ := newAuthTestMux(t)
	repo := svc.Repo()

	adminID, err := repo.CreateUser(t.Context(), "boss", "Boss", "admin")
	if err != nil {
		t.Fatal(err)
	}
	adminHash, _ := auth.HashPIN("9876")
	if err := repo.SetUserPIN(t.Context(), adminID, adminHash); err != nil {
		t.Fatal(err)
	}
	admin := auth.User{ID: adminID, Role: "admin", DisplayName: "Boss"}
	cashier := auth.User{ID: "c1", Role: "cashier", DisplayName: "Cash"}

	// Cashiers cannot open the users page (GET stays a flat 403 — elevation
	// is for mutations only, ADR-0052 §2). The mutating APIs (ut-docs#795)
	// no longer flat-403 a denied cashier: with no override_pin supplied,
	// checkOrElevate renders the in-place elevation prompt instead (200,
	// htmx-swappable), same shape as every other checkOrElevate site.
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/users", nil), cashier)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cashier /users = %d, want 403", rec.Code)
	}
	// ut-docs#1458: GET /users must render the full layout on 403 too,
	// not a bare rail-less body (same fix class as #1455).
	if body := rec.Body.String(); !strings.Contains(body, `class="nav"`) {
		t.Fatalf("cashier's 403 on GET /users has no nav rail:\n%s", body)
	}
	if rec := postForm(mux, "/api/users", url.Values{"username": {"x"}, "display_name": {"x"}, "role": {"cashier"}}, &cashier); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "elevation-dialog") {
		t.Fatalf("cashier create = %d, want 200 with the elevation prompt: %s", rec.Code, rec.Body.String())
	}

	// Admin creates a cashier and sets their PIN. ut-docs#795: success is
	// now an in-place htmx confirmation (200), not a 303 redirect.
	if rec := postForm(mux, "/api/users", url.Values{"username": {"jo"}, "display_name": {"Jo"}, "role": {"cashier"}}, &admin); rec.Code != http.StatusOK {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
	}
	users, _ := repo.ListUsers(t.Context())
	var joID string
	for _, u := range users {
		if u.Username == "jo" {
			joID = u.ID
		}
	}
	if joID == "" {
		t.Fatal("jo not created")
	}
	if rec := postForm(mux, "/api/users/"+joID+"/pin", url.Values{"pin": {"1234"}}, &admin); rec.Code != http.StatusOK {
		t.Fatalf("set pin = %d: %s", rec.Code, rec.Body.String())
	}
	if _, _, err := svc.Login(t.Context(), "1234"); err != nil {
		t.Fatalf("jo cannot log in after PIN set: %v", err)
	}

	// A PIN already owned by someone else is refused (PIN-only login).
	// ut-docs#795 review Blocker 2: the error renders inline (no
	// redirect/Location to inspect) with status ALWAYS 200 (a non-2xx here
	// would never be swapped by htmx) and X-UT-Response: refused as the
	// actual "this was a refusal, not a success" signal.
	if rec := postForm(mux, "/api/users/"+adminID+"/pin", url.Values{"pin": {"1234"}}, &admin); rec.Code != http.StatusOK || rec.Header().Get("X-UT-Response") != "refused" || !strings.Contains(rec.Body.String(), httpx.T("en", "users.error.pin_taken")) {
		t.Fatalf("duplicate pin: code=%d X-UT-Response=%q body=%q", rec.Code, rec.Header().Get("X-UT-Response"), rec.Body.String())
	}

	// The last active admin with a PIN cannot be deactivated.
	if rec := postForm(mux, "/api/users/"+adminID+"/active", url.Values{"active": {"0"}}, &admin); rec.Code != http.StatusOK || rec.Header().Get("X-UT-Response") != "refused" || !strings.Contains(rec.Body.String(), httpx.T("en", "users.error.last_admin")) {
		t.Fatalf("last admin: code=%d X-UT-Response=%q body=%q", rec.Code, rec.Header().Get("X-UT-Response"), rec.Body.String())
	}

	// Deactivating jo revokes jo's sessions.
	_, tok, err := svc.Login(t.Context(), "1234")
	if err != nil {
		t.Fatal(err)
	}
	if rec := postForm(mux, "/api/users/"+joID+"/active", url.Values{"active": {"0"}}, &admin); rec.Code != http.StatusOK {
		t.Fatalf("deactivate = %d: %s", rec.Code, rec.Body.String())
	}
	if _, ok := svc.Resolve(t.Context(), tok); ok {
		t.Error("deactivated user's session still resolves")
	}
}

// ut-docs#1096: login.html and setup.html are standalone documents (their
// own <html>, bypassing web/ui/layouts/base.html) and were shipping without
// web/public/osk.js at all — a keyboard-less touchscreen till could
// neither complete setup (11 text inputs) nor sign in (2) afterwards.
// Static presence (scripts/ci/guard-osk-loaded.sh) catches "the tag is
// missing"; this proves the actual rendered response carries it, same
// split as guard-autofill-suppression.sh / autofill-suppression-400.spec.ts.
// Also asserts body[data-osk] now reaches these two pages — before this
// fix neither template set the attribute at all, so osk.js's own
// `document.body.dataset.osk || 'auto'` read silently fell back to "auto"
// regardless of the operator's forced Settings choice (osk_mode_test.go
// covers that mechanism on base-layout pages; these two pages bypass the
// layout the same way they bypass osk.js).
func TestLoginAndSetupLoadOnScreenKeyboard(t *testing.T) {
	withOSLocale(t, "", "")
	mux, _, _ := newAuthTestMux(t)

	assertOSK := func(label string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: code=%d, want 200", label, rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, `src="/public/osk.js`) {
			t.Errorf("%s: response never loads osk.js — keyboard-less touchscreen till locked out", label)
		}
		if !strings.Contains(body, `data-osk="auto"`) {
			t.Errorf("%s: <body> missing data-osk=\"auto\" — the OSK mode setting can't reach this page", label)
		}
	}

	// Fresh DB: GET /setup renders login.html's sibling standalone document
	// directly (first-boot wizard).
	assertOSK("GET /setup (first boot)", get(t, mux, "/setup"))

	// Complete first-boot setup so /login renders its normal PIN keypad
	// (a fresh DB's GET /login redirects to /setup instead, per
	// TestFirstBootSetupThenLogin above) — same route both real forms of
	// login.html (first-boot admin-PIN-creation and the regular keypad)
	// take through the one template, so this also covers the firstBoot
	// branch implicitly.
	if rec := postForm(mux, "/api/auth/setup", url.Values{"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Test Shop"}}, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("setup: code=%d body=%s", rec.Code, rec.Body.String())
	}
	assertOSK("GET /login (keypad)", get(t, mux, "/login"))
}

// ut-docs#1126 review finding F2: the e2e coverage added alongside this fix
// (e2e/tests/login.spec.ts) drives a real browser at UT_UI_SCALE's default
// (1.0), where "--ui-scale: 1" and no --ui-scale attribute at all are
// indistinguishable once app.css's calc(var(--ui-scale, 1) * ...) fallback
// kicks in — so a broken "fix" that just deletes the inline style entirely
// would still pass every browser assertion. Only a non-default scale value
// makes the attribute's actual presence and content observable, and that's
// exactly what a Go-level render test (no browser, no CSS evaluation) can
// assert directly on the response body — this is the property the e2e
// suite structurally cannot see. Mirrors TestLoginAndSetupLoadOnScreenKeyboard
// just above (same two-page, first-boot-then-login shape).
func TestLoginAndSetupUseFluidUIScaleCSSVariable(t *testing.T) {
	withOSLocale(t, "", "")
	mux, _, _ := newAuthTestMux(t)
	httpx.InitUIScale(1.3) // after the helper: chdirRoot resets globals (ut-docs#3822)
	t.Cleanup(func() { httpx.InitUIScale(1.0) })

	assertUIScale := func(label string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: code=%d, want 200", label, rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, `style="--ui-scale: 1.3"`) {
			t.Errorf("%s: <html> missing style=\"--ui-scale: 1.3\" — the operator's Settings > UI scale choice can't reach this page, or the fluid viewport mechanism was dropped instead of wired", label)
		}
		// Locks in the actual regression this card fixed: the OLD mechanism
		// rendered a fixed "font-size: <n>px" on <html> instead, independent
		// of viewport. If this ever reappears, --ui-scale was removed rather
		// than added alongside it.
		if strings.Contains(body, `style="font-size:`) {
			t.Errorf("%s: <html> still sets a fixed inline font-size — the pre-ut-docs#161 mechanism regressed back in", label)
		}
	}

	// Fresh DB: GET /setup renders login.html's sibling standalone document
	// directly (first-boot wizard).
	assertUIScale("GET /setup (first boot)", get(t, mux, "/setup"))

	// Complete first-boot setup so /login renders its normal PIN keypad.
	if rec := postForm(mux, "/api/auth/setup", url.Values{"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Test Shop"}}, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("setup: code=%d body=%s", rec.Code, rec.Body.String())
	}
	assertUIScale("GET /login (keypad)", get(t, mux, "/login"))
}

// ut-docs#3116: the bare first-boot fallback must name the shop like the
// wizard does (#3096) — never finish first boot on migration 001's seeded
// "My Store". A refusal saves nothing: no PIN, no rename, still first boot.
func TestBareFirstBootSetupRequiresShopName(t *testing.T) {
	withOSLocale(t, "", "")
	mux, svc, d := newAuthTestMux(t)
	ctx := t.Context()

	for _, name := range []string{"", "   ", "My Store", "my store", "Universal Till store", "My Shop", strings.Repeat("é", config.MaxStoreNameRunes+1)} {
		rec := postForm(mux, "/api/auth/setup", url.Values{"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {name}}, nil)
		body := rec.Body.String()
		if rec.Code != http.StatusOK || !strings.Contains(body, `action="/api/auth/setup"`) {
			t.Fatalf("store_name=%q: want the setup form re-rendered, got code=%d", name, rec.Code)
		}
		want := template.HTMLEscapeString(httpx.T("en", "setup.error.store_name_required"))
		if !strings.Contains(body, want) {
			t.Errorf("store_name=%q: want the translated %q error, body lacks it", name, want)
		}
		if !strings.Contains(body, `name="store_name" maxlength="`+strconv.Itoa(config.MaxStoreNameRunes)+`" placeholder="My Shop" value=""`) {
			t.Errorf("store_name=%q: a refused name must not be echoed back into the form", name)
		}
		if first, err := svc.NeedsFirstBoot(ctx); err != nil || !first {
			t.Fatalf("store_name=%q: a refused setup must stay first boot (first=%v err=%v)", name, first, err)
		}
		if _, _, err := svc.Login(ctx, "2468"); err == nil {
			t.Fatalf("store_name=%q: a refused setup must not set a PIN", name)
		}
	}

	// A PIN error keeps the typed shop name so it isn't retyped.
	rec := postForm(mux, "/api/auth/setup", url.Values{"pin": {"2468"}, "pin_confirm": {"8642"}, "store_name": {"Corner Café"}}, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `value="Corner Café"`) {
		t.Fatalf("PIN mismatch should re-render with the typed shop name: code=%d", rec.Code)
	}

	rec = postForm(mux, "/api/auth/setup", url.Values{"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"  Corner Café  "}}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("setup with a real shop name: code=%d loc=%q body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	if v, ok, _ := d.Settings.Get(ctx, "store.name"); !ok || v != "Corner Café" {
		t.Errorf("store.name = %q ok=%v, want %q", v, ok, "Corner Café")
	}
}

// ut-docs#4391: the bare first-boot form may carry an optional till_name —
// absent leaves till.name unset (the name-shop gate asks later), present and
// valid is stored, present and invalid refuses the whole setup.
func TestFirstBootSetup_TillName(t *testing.T) {
	withOSLocale(t, "", "")
	for _, bad := range []string{"  ", strings.Repeat("é", 61), "a\nb"} {
		mux, svc, d := newAuthTestMux(t)
		rec := postForm(mux, "/api/auth/setup", url.Values{"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Corner Café"}, "till_name": {bad}}, nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), template.HTMLEscapeString(httpx.T("en", "tills.pairing.error.name_required_field"))) {
			t.Fatalf("till_name=%q: code=%d, want the login page with the till-name error", bad, rec.Code)
		}
		if v, _, _ := d.Settings.Get(t.Context(), "store.name"); v == "Corner Café" {
			t.Errorf("till_name=%q: store.name written on refusal", bad)
		}
		if first, err := svc.NeedsFirstBoot(t.Context()); err != nil || !first {
			t.Errorf("till_name=%q: must stay first boot", bad)
		}
	}
	mux, _, d := newAuthTestMux(t)
	rec := postForm(mux, "/api/auth/setup", url.Values{"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Corner Café"}, "till_name": {" Front counter "}}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("valid: code=%d", rec.Code)
	}
	if v, _, _ := d.Settings.Get(t.Context(), "till.name"); v != "Front counter" {
		t.Errorf("till.name=%q", v)
	}
	mux, _, d = newAuthTestMux(t)
	rec = postForm(mux, "/api/auth/setup", url.Values{"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Corner Café"}}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("absent: code=%d", rec.Code)
	}
	if v, _, _ := d.Settings.Get(t.Context(), "till.name"); v != "" {
		t.Errorf("absent till_name must leave till.name unset, got %q", v)
	}
}

// ut-docs#7717 (Tester): like till_name, the bare first-boot form may carry an
// optional town or city. Absent leaves store.city unset (the name-shop gate
// asks a manager later); present and valid is stored; present and refused
// (bidi override, blank, over 80 runes) refuses the whole setup, nothing saved.
func TestFirstBootSetup_City(t *testing.T) {
	withOSLocale(t, "", "")
	for _, bad := range []string{"  ", "Le‮eds", strings.Repeat("é", 81)} {
		mux, svc, d := newAuthTestMux(t)
		rec := postForm(mux, "/api/auth/setup", url.Values{"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Corner Café"}, "city": {bad}}, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("city=%q: code=%d, want the login page with the city error", bad, rec.Code)
		}
		if v, _, _ := d.Settings.Get(t.Context(), "store.name"); v == "Corner Café" {
			t.Errorf("city=%q: store.name written on refusal", bad)
		}
		if v, _, _ := d.Settings.Get(t.Context(), "store.city"); v != "" {
			t.Errorf("city=%q: store.city written on refusal: %q", bad, v)
		}
		if first, err := svc.NeedsFirstBoot(t.Context()); err != nil || !first {
			t.Errorf("city=%q: must stay first boot", bad)
		}
	}
	mux, _, d := newAuthTestMux(t)
	rec := postForm(mux, "/api/auth/setup", url.Values{"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Corner Café"}, "city": {" Leeds "}}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("valid: code=%d", rec.Code)
	}
	if v, _, _ := d.Settings.Get(t.Context(), "store.city"); v != "Leeds" {
		t.Errorf("store.city=%q, want Leeds", v)
	}
	mux, _, d = newAuthTestMux(t)
	rec = postForm(mux, "/api/auth/setup", url.Values{"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Corner Café"}}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("absent: code=%d", rec.Code)
	}
	if v, _, _ := d.Settings.Get(t.Context(), "store.city"); v != "" {
		t.Errorf("absent city must leave store.city unset, got %q", v)
	}
}

// ut-docs#5774: the bare first-boot fallback accepts a shop name up to
// config.MaxStoreNameRunes runes (the Settings and ut-cloud limit), not 60.
func TestBareFirstBootSetupAcceptsSharedShopNameLimit(t *testing.T) {
	withOSLocale(t, "", "")
	for _, name := range []string{strings.Repeat("a", config.MaxStoreNameRunes), strings.Repeat("é", config.MaxStoreNameRunes)} {
		mux, svc, d := newAuthTestMux(t)
		rec := postForm(mux, "/api/auth/setup", url.Values{"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {name}}, nil)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("%d-rune name: code=%d, want 303 (accepted)", len([]rune(name)), rec.Code)
		}
		if first, err := svc.NeedsFirstBoot(t.Context()); err != nil || first {
			t.Fatalf("%d-rune name: first boot not finished (first=%v err=%v)", len([]rune(name)), first, err)
		}
		if got, _, _ := d.Settings.Get(t.Context(), "store.name"); got != name {
			t.Fatalf("saved store.name has %d runes, want the %d-rune name", len([]rune(got)), len([]rune(name)))
		}
	}
}
