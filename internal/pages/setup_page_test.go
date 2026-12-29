package pages

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/settings"
)

// initAuthTestI18n loads the real locale bundle so templates that call {{ T }}
// (login/setup/pin/session-chip and the enrol error spans) render real text.
func initAuthTestI18n(t *testing.T) {
	t.Helper()
	i18n, err := config.NewI18n(filepath.Join("web", "locales"), "en")
	if err != nil {
		t.Fatalf("i18n: %v", err)
	}
	httpx.InitI18n(i18n, "en")
}

// newFullAuthDeps wires the auth/setup/settings handlers against a real
// migrated schema (openPagesTestDB, ut-docs#1657/#1677) plus a live
// Engine/Settings/AuthSvc — everything the setup wizard and the settings
// API endpoints touch. Distinct from newAuthTestMux, which has no Engine.
// Used to hand-roll its own users/sessions/audit_log/settings/registers/
// roles/permission_actions/role_permissions schema plus its own
// country_settings DDL (via the since-removed seedCountrySettingsTable) —
// all now provided, schema and seed rows alike, by the real migration set.
func newFullAuthDeps(t *testing.T) (*http.ServeMux, *auth.Service, *common.Deps) {
	t.Helper()
	chdirRoot(t)
	pinCurrency(t, "GBP") // handlers under test may InitCurrency(non-GBP); undone at test end
	initAuthTestI18n(t)
	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })
	// audit_log.actor_id has a real FK to users(id); mgrUser (settings_page_test.go)
	// and other synthetic sessions injected via auth.WithUser across this
	// helper's many callers need a matching real row.
	if _, err := db.Exec(`INSERT INTO users(id, username, display_name, role) VALUES ('m1', 'm1', 'Mgr', 'manager')`); err != nil {
		t.Fatalf("seed test manager: %v", err)
	}
	svc := auth.NewService(db)
	store := settings.NewStore(db)
	engine := pos.NewServiceWithResolver(pos.Config{}, stubResolver{})
	d := &common.Deps{
		Db:       db,
		Settings: store,
		Engine:   engine,
		AuthSvc:  svc,
		Cfg:      &config.Config{Theme: "default"},
		Menu:     []common.MenuItem{{Href: "/", Label: "Home"}},
		// Shell mirrors pages.Init's production wiring (ADR-0064): the
		// window-state endpoint and the Display card read it. Handlers stay
		// nil-safe for the bare-Deps helpers that predate this field.
		Shell: common.NewShellChannel(common.DefaultWindowMode),
	}
	// Mirror the desktop-shell topology: in production
	// NewShellPollWindowController marks the channel as the exit path
	// (review of ut-docs#1039, blocker 2). WindowCtl itself stays nil here
	// — several tests assert the handlers' nil fallback — so mark the
	// channel directly; tests for the Pi kiosk topology build their own
	// unmarked channel.
	d.Shell.MarkExitPath()
	// ut-docs#4015: the wizard and a settings country change start the
	// phone_e164 back-fill on AsyncWork; drain it before db.Close above
	// (cleanups run LIFO) — see async_cleanup_ordering_test.go.
	t.Cleanup(d.WaitForAsyncWork)
	mux := http.NewServeMux()
	registerAuth(mux, d, svc)
	registerSetup(mux, d, svc)
	registerSettings(mux, d)
	registerWindowState(mux, d) // ut-docs#611: desktop shell's pre-login window-mode read
	return mux, svc, d
}

// sessionCookie pulls the freshly-set session token out of a response.
func sessionCookie(rec *httptest.ResponseRecorder) string {
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.CookieName {
			return c.Value
		}
	}
	return ""
}

// The guided wizard (POST /api/setup) is the primary first-boot path — distinct
// from the bare POST /api/auth/setup fallback that TestFirstBootSetupThenLogin
// already covers. It applies country/currency/tax + store name, then creates the
// admin and signs in.
func TestSetupWizardHappyPath(t *testing.T) {
	mux, svc, d := newFullAuthDeps(t)

	rec := postForm(mux, "/api/setup", url.Values{
		"pin":          {"2468"},
		"pin_confirm":  {"2468"},
		"country":      {"GB"},
		"currency":     {"GBP"},
		"tax_rate_pct": {"20"},
		"store_name":   {"Corner Shop"},
		"till_name":    {"Till 1"}, "city": {"Leeds"},
	}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/import?welcome=1" {
		t.Fatalf("wizard setup: code=%d loc=%q body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	cookie := sessionCookie(rec)
	if cookie == "" {
		t.Fatal("wizard setup did not set a session cookie")
	}
	if u, ok := svc.Resolve(t.Context(), cookie); !ok || u.Role != "admin" {
		t.Fatalf("wizard session resolves to %+v ok=%v, want admin", u, ok)
	}
	// Country/currency/tax and the store name were persisted.
	if name, ok, _ := d.Settings.Get(t.Context(), "store.name"); !ok || name != "Corner Shop" {
		t.Fatalf("store.name = %q ok=%v", name, ok)
	}
	if done, ok, _ := d.Settings.Get(t.Context(), "setup.completed"); !ok || done != "true" {
		t.Fatalf("setup.completed = %q ok=%v", done, ok)
	}
	if d.CurrentState().Currency != "GBP" || d.CurrentState().TaxRateBP != 2000 {
		t.Fatalf("state not applied: %+v", d.CurrentState())
	}
	// The admin PIN works at the keypad.
	if _, _, err := svc.Login(t.Context(), "2468"); err != nil {
		t.Fatalf("admin cannot log in after wizard: %v", err)
	}
}

func TestSetupJoinDiscoveryIncludesAndroidSettingsHint(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup?lang=en", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /setup = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Is the main till an Android tablet?", "Settings", "Tills", "devices",
		"Allow other tills on this network",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("setup join page missing %q", want)
		}
	}
	if !strings.Contains(body, "i18n.noneFound + ' ' + i18n.androidHint") {
		t.Fatal("setup discovery empty result does not append the Android hint")
	}
}

// TestSetupWizardDrivesDisplayedSymbolFromCurrencyCodeAlone is the regression
// test for ut-docs#1172: a live German till's DB showed a wizard-committed
// "store.currency"="EUR" alongside a stale "store.currency_symbol"="£" left
// over from the GB boot default, because the wizard set the former but never
// the latter. The fix is not to also start writing the symbol — every real
// symbol display (the {{ money }} template func, receipts included) already
// derives it from httpx.ActiveCurrency(), keyed off store.currency alone via
// httpx's currency registry (internal/httpx/currency.go) — so the field
// itself is dead and removed. Prove both halves: the wizard-derived symbol
// is correct end to end for a non-GB country, and the dead setting never
// gets persisted at all.
func TestSetupWizardDrivesDisplayedSymbolFromCurrencyCodeAlone(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	t.Cleanup(func() { httpx.InitCurrency("GBP") }) // process-global, reset for later tests in this package

	rec := postForm(mux, "/api/setup", url.Values{
		"pin": {"2468"}, "pin_confirm": {"2468"},
		"country": {"DE"}, "currency": {"EUR"}, "currency_touched": {"1"},
		"tax_rate_pct": {"19"}, "store_name": {"Bäckerei Berlin"}, "till_name": {"Till 1"}, "city": {"Leeds"},
	}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("wizard setup: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := httpx.ActiveCurrency().Display; got != "€" {
		t.Fatalf("httpx.ActiveCurrency().Display = %q after a DE/EUR wizard commit, want %q — this is what every real money display (receipts included) actually renders", got, "€")
	}
	if _, ok, _ := d.Settings.Get(t.Context(), "store.currency_symbol"); ok {
		t.Fatal("wizard commit wrote store.currency_symbol — this setting is dead (ut-docs#1172) and must never be persisted, live or stale")
	}
}

// TestSetupWizardCurrencyConfirmedOnlyWhenOperatorTouchedCountrySelect is the
// regression test for ut-docs#970 review finding F3: country/currency start
// PRE-FILLED from OS locale + timezone detection (ut-docs#590), not from an
// operator choice, so a submitted non-blank currency field alone proves
// nothing — the wizard can complete with the operator never having opened
// the country step at all. web/ui/pages/setup.html's currency_touched hidden
// field only flips to "1" on a genuine @change on the country select.
func TestSetupWizardCurrencyConfirmedOnlyWhenOperatorTouchedCountrySelect(t *testing.T) {
	t.Run("no currency_touched field (operator never opened the country step)", func(t *testing.T) {
		mux, _, d := newFullAuthDeps(t)
		rec := postForm(mux, "/api/setup", url.Values{
			"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Test Shop"}, "till_name": {"Till 1"}, "city": {"Leeds"},
			"country": {"GB"}, "currency": {"GBP"}, "tax_rate_pct": {"20"},
		}, nil)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("wizard setup: code=%d body=%s", rec.Code, rec.Body.String())
		}
		if confirmed, ok, _ := d.Settings.Get(t.Context(), common.KeyCurrencyConfirmed); ok && confirmed == "true" {
			t.Fatalf("currency marked confirmed with no currency_touched field — a completed wizard alone must not count as an operator choice")
		}
	})
	t.Run("currency_touched=1 (operator actually used the country select)", func(t *testing.T) {
		mux, _, d := newFullAuthDeps(t)
		rec := postForm(mux, "/api/setup", url.Values{
			"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Test Shop"}, "till_name": {"Till 1"}, "city": {"Leeds"},
			"country": {"GB"}, "currency": {"GBP"}, "tax_rate_pct": {"20"}, "currency_touched": {"1"},
		}, nil)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("wizard setup: code=%d body=%s", rec.Code, rec.Body.String())
		}
		if confirmed, ok, err := d.Settings.Get(t.Context(), common.KeyCurrencyConfirmed); err != nil || !ok || confirmed != "true" {
			t.Fatalf("currency_confirmed = (%q, %v, %v), want (true, true, nil) when the operator touched the country select", confirmed, ok, err)
		}
	})
	t.Run("currency_touched=1 but an unrecognised currency code is rejected, not confirmed", func(t *testing.T) {
		mux, _, d := newFullAuthDeps(t)
		rec := postForm(mux, "/api/setup", url.Values{
			"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Test Shop"}, "till_name": {"Till 1"}, "city": {"Leeds"},
			"country": {"GB"}, "currency": {"NOTREAL"}, "tax_rate_pct": {"20"}, "currency_touched": {"1"},
		}, nil)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("wizard setup: code=%d body=%s", rec.Code, rec.Body.String())
		}
		if confirmed, ok, _ := d.Settings.Get(t.Context(), common.KeyCurrencyConfirmed); ok && confirmed == "true" {
			t.Fatalf("an unrecognised currency code must not be accepted or marked confirmed")
		}
	})
}

// TestSetupWizardDerivesLocaleFromCountry is the regression test for
// ut-docs#1027: the wizard prefilled currency/tax from the chosen country but
// never derived store.locale, so a German shop shipped running en-US.
// store.locale is derived server-side from the posted "country" against
// country_settings — a posted "locale" field, if any, is ignored (review
// finding: this endpoint is auth-exempt during first boot, so the value
// must come from our own seeded data, never from client-supplied text).
func TestSetupWizardDerivesLocaleFromCountry(t *testing.T) {
	t.Run("DE derives de-DE (non-RTL, safe even with no language pack installed)", func(t *testing.T) {
		mux, _, d := newFullAuthDeps(t)
		rec := postForm(mux, "/api/setup", url.Values{
			"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Test Shop"}, "till_name": {"Till 1"}, "city": {"Leeds"},
			"country": {"DE"}, "currency": {"EUR"}, "tax_rate_pct": {"19"},
		}, nil)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("wizard setup: code=%d body=%s", rec.Code, rec.Body.String())
		}
		if got := d.CurrentState().Locale; got != "de-DE" {
			t.Fatalf("store.locale = %q, want de-DE", got)
		}
	})
	t.Run("GB derives en-GB", func(t *testing.T) {
		mux, _, d := newFullAuthDeps(t)
		rec := postForm(mux, "/api/setup", url.Values{
			"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Test Shop"}, "till_name": {"Till 1"}, "city": {"Leeds"},
			"country": {"GB"}, "currency": {"GBP"}, "tax_rate_pct": {"20"},
		}, nil)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("wizard setup: code=%d body=%s", rec.Code, rec.Body.String())
		}
		if got := d.CurrentState().Locale; got != "en-GB" {
			t.Fatalf("store.locale = %q, want en-GB", got)
		}
	})
	t.Run("AE derives ar-AE (RTL, but ar ships bundled — safe)", func(t *testing.T) {
		mux, _, d := newFullAuthDeps(t)
		rec := postForm(mux, "/api/setup", url.Values{
			"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Test Shop"}, "till_name": {"Till 1"}, "city": {"Leeds"},
			"country": {"AE"}, "currency": {"AED"}, "tax_rate_pct": {"5"},
		}, nil)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("wizard setup: code=%d body=%s", rec.Code, rec.Body.String())
		}
		if got := d.CurrentState().Locale; got != "ar-AE" {
			t.Fatalf("store.locale = %q, want ar-AE", got)
		}
	})
	t.Run("a posted locale field is ignored — server derives from country, not client text", func(t *testing.T) {
		mux, _, d := newFullAuthDeps(t)
		rec := postForm(mux, "/api/setup", url.Values{
			"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Test Shop"}, "till_name": {"Till 1"}, "city": {"Leeds"},
			"country": {"DE"}, "currency": {"EUR"}, "tax_rate_pct": {"19"}, "locale": {"xx-NOTREAL"},
		}, nil)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("wizard setup: code=%d body=%s", rec.Code, rec.Body.String())
		}
		if got := d.CurrentState().Locale; got != "de-DE" {
			t.Fatalf("store.locale = %q, want de-DE (posted locale must be ignored)", got)
		}
	})
	t.Run("PK derives ur-PK but ur is NOT bundled (RTL + unavailable) — leaves the existing locale untouched", func(t *testing.T) {
		mux, _, d := newFullAuthDeps(t)
		// Seed a genuinely non-blank, non-PK-related locale so "untouched"
		// is a real assertion (review finding: an empty-string baseline
		// makes this pass even with the guard deleted).
		d.UpdateState(func(s *common.RuntimeState) { s.Locale = "tr" })
		rec := postForm(mux, "/api/setup", url.Values{
			"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Test Shop"}, "till_name": {"Till 1"}, "city": {"Leeds"},
			"country": {"PK"}, "currency": {"PKR"}, "tax_rate_pct": {"18"},
		}, nil)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("wizard setup: code=%d body=%s", rec.Code, rec.Body.String())
		}
		if got := d.CurrentState().Locale; got != "tr" {
			t.Fatalf("store.locale = %q, want unchanged \"tr\" (ur-PK is RTL and not installed, must not be preset)", got)
		}
	})
	t.Run("OTHER (no mapped default) leaves the existing locale untouched", func(t *testing.T) {
		mux, _, d := newFullAuthDeps(t)
		d.UpdateState(func(s *common.RuntimeState) { s.Locale = "tr" })
		rec := postForm(mux, "/api/setup", url.Values{
			"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Test Shop"}, "till_name": {"Till 1"}, "city": {"Leeds"},
			"country": {"OTHER"}, "currency": {"USD"}, "tax_rate_pct": {"0"},
		}, nil)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("wizard setup: code=%d body=%s", rec.Code, rec.Body.String())
		}
		if got := d.CurrentState().Locale; got != "tr" {
			t.Fatalf("store.locale = %q, want unchanged \"tr\"", got)
		}
	})
}

// ut-docs#429: a genuinely fresh till, taken through the guided wizard with
// no other setup, must be able to open a shift immediately afterward. The
// wizard provisions an admin + PIN as real usable state; it must provision a
// register the same way. web/ui/pages/shifts.html's register <select> is
// driven entirely from POSRepo.ListRegisters — before this fix the wizard
// never inserted a row there, so the template fell back to a hardcoded
// <option value="reg-default"> that didn't exist in the DB, and submitting
// Open Shift 500'd on a FOREIGN KEY constraint failure.
func TestSetupWizardCreatesDefaultRegister(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)

	rec := postForm(mux, "/api/setup", url.Values{
		"pin":          {"2468"},
		"pin_confirm":  {"2468"},
		"country":      {"GB"},
		"currency":     {"GBP"},
		"tax_rate_pct": {"20"},
		"store_name":   {"Corner Shop"},
		"till_name":    {"Till 1"}, "city": {"Leeds"},
	}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/import?welcome=1" {
		t.Fatalf("wizard setup: code=%d loc=%q body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}

	regs, err := data.NewPOSRepo(d.Db).ListRegisters(t.Context())
	if err != nil {
		t.Fatalf("ListRegisters: %v", err)
	}
	if len(regs) != 1 {
		t.Fatalf("ListRegisters after wizard = %+v, want exactly one register", regs)
	}
}

// The wizard's shop-name step also carries the primary till's own name
// (ut-docs#396, distinct from a replica's sync.till_name) — submitting it
// persists till.name, trimmed. It is required (ut-docs#4146): see
// TestSetupWizardRefusesBlankOrInvalidTillName.
func TestSetupWizardTillName(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)

	rec := postForm(mux, "/api/setup", url.Values{
		"pin":          {"2468"},
		"pin_confirm":  {"2468"},
		"country":      {"GB"},
		"currency":     {"GBP"},
		"tax_rate_pct": {"20"},
		"store_name":   {"Corner Shop"},
		"till_name":    {"  Front Register  "}, "city": {"Leeds"},
	}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/import?welcome=1" {
		t.Fatalf("wizard setup with till_name: code=%d loc=%q body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	if name, ok, _ := d.Settings.Get(t.Context(), "till.name"); !ok || name != "Front Register" {
		t.Fatalf("till.name = %q ok=%v, want %q", name, ok, "Front Register")
	}
}

// ut-docs#4146: the till has no default name either — a blank,
// whitespace-only, control-character or over-long till_name is refused
// before anything is saved, and the wizard re-opens on the shop/till-name
// step (4) with the error and the shop name the operator typed kept.
func TestSetupWizardRefusesBlankOrInvalidTillName(t *testing.T) {
	cases := map[string]url.Values{
		"omitted":       {},
		"blank":         {"till_name": {""}},
		"whitespace":    {"till_name": {"  \t "}},
		"control char":  {"till_name": {"Front\x01Till"}},
		"over 60 runes": {"till_name": {strings.Repeat("é", 61)}},
	}
	for label, extra := range cases {
		// ut-docs#5862: a bad character has its own message; the rest keep
		// the name-required one.
		errKey := "tills.pairing.error.name_required_field"
		if label == "control char" {
			errKey = "common.error.name_invalid_characters"
		}
		if label == "over 60 runes" { // ut-docs#5898
			errKey = keyTillNameTooLong
		}
		t.Run(label, func(t *testing.T) {
			mux, svc, d := newFullAuthDeps(t)
			form := url.Values{
				"pin": {"2468"}, "pin_confirm": {"2468"},
				"country": {"GB"}, "currency": {"GBP"}, "tax_rate_pct": {"20"},
				"store_name": {"Corner Shop"},
			}
			for k, v := range extra {
				form[k] = v
			}
			rec := postForm(mux, "/api/setup", form, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("code=%d loc=%q, want a 200 wizard re-render", rec.Code, rec.Header().Get("Location"))
			}
			body := rec.Body.String()
			want := template.HTMLEscapeString(httpx.T("en", errKey))
			if !strings.Contains(body, `<p class="login-error" role="alert">`+want+`</p>`) {
				t.Errorf("re-render lacks the %q error: %s", want, body)
			}
			if !strings.Contains(body, "step: 4,") {
				t.Error("re-render must open on the shop/till-name step (4)")
			}
			if !strings.Contains(body, `value="Corner Shop"`) {
				t.Error("re-render must keep the shop name the operator typed")
			}
			// A refused till name is not echoed back (same rule as a refused
			// shop name), so the field is empty and Next stays disabled
			// rather than looking filled with an invisible bad character.
			if !strings.Contains(body, `name="till_name" maxlength="60" value=""`) {
				t.Error("re-render must not echo a refused till name back into the field")
			}
			if sessionCookie(rec) != "" {
				t.Fatal("a refused wizard submit must not sign anyone in")
			}
			if fb, _ := svc.NeedsFirstBoot(t.Context()); !fb {
				t.Fatal("a refused wizard submit must leave the till in first-boot state (no operator created)")
			}
			if sn, _, _ := d.Settings.Get(t.Context(), "store.name"); sn == "Corner Shop" {
				t.Fatal("a refused wizard submit must not save the shop name")
			}
			if tn, ok, _ := d.Settings.Get(t.Context(), "till.name"); ok {
				t.Fatalf("a refused wizard submit must not save a till name, got %q", tn)
			}
			if done, _, _ := d.Settings.Get(t.Context(), "setup.completed"); done == "true" {
				t.Fatal("a refused wizard submit must not mark setup completed")
			}
		})
	}
}

// Any other wizard error keeps the till name the operator typed, so a PIN
// typo doesn't send them back to an empty till-name field (ut-docs#4146).
func TestSetupWizardRerenderKeepsTillName(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	rec := postForm(mux, "/api/setup", url.Values{
		"pin": {"2468"}, "pin_confirm": {"1357"},
		"country": {"GB"}, "currency": {"GBP"}, "tax_rate_pct": {"20"},
		"store_name": {"Corner Shop"}, "till_name": {"Front Register"}, "city": {"Leeds"},
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("PIN mismatch: code=%d, want a 200 wizard re-render", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `name="till_name" maxlength="60" value="Front Register"`) {
		t.Error("a PIN-mismatch re-render must keep the till name the operator typed")
	}
}

// The step-4 till-name field never falls back to a default ("Till 1") on
// first render, and is marked aria-required (ut-docs#4146).
func TestSetupWizardTillNameFieldHasNoDefault(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	body := getSetup(mux, "?lang=en", "").Body.String()
	if !strings.Contains(body, `name="till_name" maxlength="60" value="" x-model="tillName" aria-required="true"`) {
		t.Errorf("GET /setup: till_name field must be empty and aria-required, body: %s", body)
	}
	if strings.Contains(body, `value="Till 1"`) {
		t.Error("GET /setup must not prefill a default till name")
	}
}

// ut-docs#3709: the wizard's restore step is gone. Whatever a stale form
// still posts for it (restore_choice, staged_import_id) is ignored: no
// deferred-prompt flag is written, no import is attempted, and the wizard
// lands on the import page's welcome mode like every other completion.
func TestSetupWizardIgnoresRetiredRestoreFields(t *testing.T) {
	for _, choice := range []string{"no", "later", "csv_excel"} {
		t.Run(choice, func(t *testing.T) {
			mux, _, d := newFullAuthDeps(t)
			rec := postForm(mux, "/api/setup", url.Values{
				"pin":         {"2468"},
				"pin_confirm": {"2468"},
				"store_name":  {"Test Shop"},
				"till_name":   {"Till 1"}, "city": {"Leeds"},
				"country":          {"GB"},
				"currency":         {"GBP"},
				"tax_rate_pct":     {"20"},
				"restore_choice":   {choice},
				"staged_import_id": {"does-not-exist"},
			}, nil)
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/import?welcome=1" {
				t.Fatalf("wizard setup restore_choice=%s: code=%d loc=%q body=%s", choice, rec.Code, rec.Header().Get("Location"), rec.Body.String())
			}
			if v, ok, _ := d.Settings.Get(t.Context(), "setup.restore_prompt_status"); ok && v != "" {
				t.Fatalf("setup.restore_prompt_status = %q, want unset", v)
			}
		})
	}
}

// getSetup issues a bare GET /setup, optionally carrying a ut_lang cookie —
// used by the detection tests below to simulate a fresh first visit (no
// cookie) vs. a repeat visit (cookie already set from an earlier pick).
func getSetup(mux *http.ServeMux, query, langCookie string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/setup"+query, nil)
	if langCookie != "" {
		req.AddCookie(&http.Cookie{Name: "ut_lang", Value: langCookie})
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// ut-docs#590: a genuinely first visit (no ?lang=, no ut_lang cookie) with an
// OS locale/timezone that resolves to a language this till actually ships
// (tr is a core locale) redirects through the existing ?lang= mechanism —
// the same one the step-1 flag buttons already use — rather than rendering
// silently in a language nobody chose.
func TestSetupWizardRedirectsToDetectedAvailableLanguage(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	withOSLocale(t, "tr_TR.UTF-8", "Europe/Istanbul")

	rec := getSetup(mux, "", "")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup?lang=tr" {
		t.Fatalf("GET /setup (tr_TR, Europe/Istanbul): code=%d loc=%q, want 303 -> /setup?lang=tr",
			rec.Code, rec.Header().Get("Location"))
	}

	// Following the redirect, the country step is pre-filled from the same
	// detection (Turkey, by timezone) — still freely changeable.
	rec = getSetup(mux, "?lang=tr", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /setup?lang=tr: code=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"country: 'TR'", "currency: 'TRY'", "tax: '20'", "taxinc: 'on'"} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /setup?lang=tr body missing %q (country prefill)", want)
		}
	}
}

// The English case is the same redirect path (en is a core locale) — this
// pins that "already the default" doesn't get special-cased into skipping
// the redirect, since that would leave the ut_lang cookie unset and detection
// would silently re-run (and re-decide) on every subsequent load.
func TestSetupWizardRedirectsToDetectedEnglishAndPrefillsGB(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	withOSLocale(t, "en_GB.UTF-8", "Europe/London")

	rec := getSetup(mux, "", "")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup?lang=en" {
		t.Fatalf("GET /setup (en_GB, Europe/London): code=%d loc=%q, want 303 -> /setup?lang=en",
			rec.Code, rec.Header().Get("Location"))
	}

	rec = getSetup(mux, "?lang=en", "")
	body := rec.Body.String()
	for _, want := range []string{"country: 'GB'", "currency: 'GBP'", "tax: '20'", "taxinc: 'on'"} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /setup?lang=en body missing %q (country prefill)", want)
		}
	}
}

// A German till (real field case, ut-docs#589's own motivating example) has
// no redirect to take — "de" isn't one of the locales this till ships today
// (core is ar/en/fa/tr only) — so it renders directly, in English, with a
// plain "de is coming soon" note rather than silently landing on English
// with no explanation. The country step still detects Germany correctly,
// independent of the language gap.
func TestSetupWizardGermanLanguageUnavailableCountryStillDetected(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	withOSLocale(t, "de_DE.UTF-8", "Europe/Berlin")

	rec := getSetup(mux, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /setup (de_DE, Europe/Berlin): code=%d, want 200 (no available-language redirect)", rec.Code)
	}
	body := rec.Body.String()
	// Assert on the note's own marker, not on the bare string "de": the page
	// already renders `name="code"` for the join step, so a bare
	// strings.Contains(body, "de") can never fail and would pass even with
	// the note removed entirely.
	if !strings.Contains(body, `data-detected-lang="de"`) {
		t.Error("GET /setup body should carry the coming-soon note naming the detected 'de' locale")
	}
	for _, want := range []string{"country: 'DE'", "currency: 'EUR'", "tax: '19'", "taxinc: 'on'"} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /setup body missing %q (country prefill)", want)
		}
	}
	// Recorded for ut-docs#589's child 3 (auto-file a board ticket for a
	// missing language) to act on later.
	if v, ok, _ := d.Settings.Get(t.Context(), "setup.detected_lang_unavailable"); !ok || v != "de" {
		t.Errorf("setup.detected_lang_unavailable = %q ok=%v, want \"de\"", v, ok)
	}
}

// Neither the language nor the timezone/locale region resolves to anything
// this wizard knows — the graceful-fallback path: render in English (the
// existing bare default), no country prefilled (a blank/placeholder select,
// never a guess), and the coming-soon note names whatever was detected.
func TestSetupWizardUnknownLocaleNoCountryGuessed(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	// Every country is pickable now, so a real region (ja_JP, Asia/Tokyo)
	// resolves to Japan; an invented region and a UTC clock resolve to nothing.
	withOSLocale(t, "ja_ZZ.UTF-8", "Etc/UTC")

	rec := getSetup(mux, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /setup (ja_ZZ, Etc/UTC): code=%d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `data-detected-lang="ja"`) {
		t.Error("GET /setup body should carry the coming-soon note naming the detected 'ja' locale")
	}
	if strings.Contains(body, "country: 'DE'") || strings.Contains(body, "country: 'GB'") ||
		strings.Contains(body, "country: 'TR'") {
		t.Error("GET /setup should not have guessed a country for an unmapped timezone/locale")
	}
	if !strings.Contains(body, "country: ''") {
		t.Error("GET /setup should leave the country unset (blank), not guess one")
	}
}

// Detection only ever drives the FIRST visit — an explicit ?lang= query
// (the step-1 buttons' own mechanism) or a cookie from an earlier visit both
// mean a choice already happened, so re-detecting would be a nag, not a
// default. Country detection stays independent and still applies.
func TestSetupWizardDetectionSkippedOnceAChoiceExists(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	withOSLocale(t, "de_DE.UTF-8", "Europe/Berlin")

	// Explicit ?lang= present: no redirect loop, no coming-soon note, even
	// though the underlying OS locale (de) would trigger one on a bare visit.
	rec := getSetup(mux, "?lang=fa", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /setup?lang=fa: code=%d", rec.Code)
	}
	// The marker, not the locale key: T resolves the key, so the key string
	// itself never appears in rendered output and asserting its absence can
	// never fail.
	if strings.Contains(rec.Body.String(), "data-detected-lang=") {
		t.Error("an explicit ?lang= must not also show the detected-language note")
	}
	// Country detection is unaffected by the language cookie/query state.
	if !strings.Contains(rec.Body.String(), "country: 'DE'") {
		t.Error("country prefill should still apply alongside an explicit ?lang=")
	}

	// A cookie from an earlier visit: same — no redirect, no note.
	rec = getSetup(mux, "", httpx.LocaleOverrideValue("en"))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /setup with existing ut_lang cookie: code=%d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "data-detected-lang=") {
		t.Error("a repeat visit (cookie already set) must not re-show the detected-language note")
	}
}

// ut-docs#2135: "a choice already happened" must mean a choice that is still
// HONOURED, not merely a cookie that exists. A stale or pre-#2135 ut_lang is
// ignored when resolving the locale, so if it also suppressed detection the
// wizard would render its fallback language with nothing having chosen it —
// reachable for real, because the Linux desktop app persists its cookie jar
// across a reinstall (cmd/unitill-desktop/webkit_linux.go).
func TestSetupWizardDetectionStillRunsForAnIgnoredLanguageCookie(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	withOSLocale(t, "tr_TR.UTF-8", "Europe/Istanbul")

	for _, cookie := range []string{
		"en",           // pre-#2135: no recorded context at all
		"en|xx|999999", // recorded against a shop default and generation that are not current
	} {
		rec := getSetup(mux, "", cookie)
		// tr is a shipped locale, so detection redirects through ?lang=
		// rather than rendering a coming-soon note.
		if rec.Code != http.StatusSeeOther {
			t.Errorf("ut_lang=%q: GET /setup code=%d, want %d — an ignored cookie "+
				"must not count as an earlier choice", cookie, rec.Code, http.StatusSeeOther)
		}
	}
}

// Review finding: a failed POST (mistyped/mismatched PIN) re-renders the same
// wizard template, and the country step's hidden currency/tax_rate_pct inputs
// are bound to the same x-data. Detection must NOT re-run on that path — the
// operator has already picked a country, and re-detecting silently replaced
// their deliberate "France, 20%" with the detected "Germany, 19%", which the
// retry would then save without ever showing them the country step again.
func TestSetupWizardPINErrorRerenderKeepsOperatorCountryNotDetected(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	withOSLocale(t, "de_DE.UTF-8", "Europe/Berlin") // detection would say DE / 19%

	form := url.Values{
		"pin": {"1234"}, "pin_confirm": {"9999"}, // mismatch → error re-render
		"country": {"FR"}, "currency": {"EUR"}, "tax_rate_pct": {"20"}, "tax_inclusive": {"on"},
	}
	req := httptest.NewRequest(http.MethodPost, "/api/setup", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	body := rec.Body.String()
	for _, want := range []string{"country: 'FR'", "currency: 'EUR'", "tax: '20'"} {
		if !strings.Contains(body, want) {
			t.Errorf("PIN-error re-render missing %q — the operator's own country pick must survive", want)
		}
	}
	for _, unwanted := range []string{"country: 'DE'", "tax: '19'"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("PIN-error re-render contains %q — detection must not overwrite a submitted choice", unwanted)
		}
	}
}

// The same path with no country submitted at all must fall back to the
// wizard's pre-#590 blank/tax-inclusive-on defaults, not to detection.
func TestSetupWizardPINErrorRerenderWithNoCountryStaysBlank(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	withOSLocale(t, "de_DE.UTF-8", "Europe/Berlin")

	form := url.Values{"pin": {"12"}, "pin_confirm": {"12"}} // too short → error re-render
	req := httptest.NewRequest(http.MethodPost, "/api/setup", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	body := rec.Body.String()
	if !strings.Contains(body, "country: ''") || !strings.Contains(body, "taxinc: 'on'") {
		t.Error("PIN-error re-render with no submitted country should stay blank with taxinc on")
	}
	if strings.Contains(body, "country: 'DE'") {
		t.Error("PIN-error re-render must not detect a country the operator never chose")
	}
}

// GET /setup and POST /api/setup both refuse to run once an operator with a PIN
// exists — the wizard window is exactly first boot.
func TestSetupWizardRefusesAfterFirstBoot(t *testing.T) {
	mux, svc, _ := newFullAuthDeps(t)

	// Seed a real operator so NeedsFirstBoot is false.
	id, err := svc.Repo().CreateUser(t.Context(), "boss", "Boss", "admin")
	if err != nil {
		t.Fatal(err)
	}
	hash, _ := auth.HashPIN("1234")
	if err := svc.Repo().SetUserPIN(t.Context(), id, hash); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("GET /setup after first boot: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	rec = postForm(mux, "/api/setup", url.Values{"pin": {"9999"}, "pin_confirm": {"9999"}}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("POST /api/setup after first boot: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	// The seeded operator's PIN is unchanged; the ignored 9999 must not log in.
	if _, _, err := svc.Login(t.Context(), "9999"); err == nil {
		t.Fatal("refused wizard must not have set any PIN")
	}
}

// Bad PIN format and mismatched confirmation re-render the wizard (step 4, the
// error slot) rather than creating an operator.
func TestSetupWizardPINValidation(t *testing.T) {
	mux, svc, _ := newFullAuthDeps(t)

	cases := []struct {
		name string
		form url.Values
	}{
		{"too short", url.Values{"pin": {"12"}, "pin_confirm": {"12"}}},
		{"non numeric", url.Values{"pin": {"abcd"}, "pin_confirm": {"abcd"}}},
		{"mismatch", url.Values{"pin": {"2468"}, "pin_confirm": {"8642"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := postForm(mux, "/api/setup", tc.form, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("re-render code=%d", rec.Code)
			}
			if !strings.Contains(rec.Body.String(), "login-error") {
				t.Fatalf("expected wizard error slot, got: %s", rec.Body.String())
			}
			if sessionCookie(rec) != "" {
				t.Fatal("a rejected wizard submit must not set a session cookie")
			}
		})
	}
	// Nothing was created.
	if fb, _ := svc.NeedsFirstBoot(t.Context()); !fb {
		t.Fatal("rejected wizard submits must leave the till in first-boot state")
	}
}

// The join-an-existing-shop step is driven entirely by htmx (hx-post, with no
// action/method fallback), so the setup page MUST load htmx.min.js. It didn't:
// the page loaded only alpine.min.js and cursor.js, which made the hx-*
// attributes inert markup and turned the Join button into a plain GET back to
// /setup. No request ever reached POST /api/setup/join, and #setup-join-msg
// never filled — from the shop owner's side the button simply did nothing, so
// a second till could not be enrolled at all (ADR-0011 D2).
//
// Found in the field on a real Pi-to-Pi setup (ut-docs#344, 2026-08-06), not
// by any test — hence this one. scripts/ci/guard-htmx-loaded.sh enforces the
// same invariant across every standalone template; this test covers the
// rendered output of the page the bug was actually reported against.
func TestSetupPageLoadsHTMXForTheJoinForm(t *testing.T) {
	// ut-docs#662: hermetic against the developer machine's real OS locale —
	// otherwise ut-docs#590's /setup detection redirect fires on any machine
	// with a locale set and this test never even reaches the wizard.
	withOSLocale(t, "", "")
	mux, _, _ := newFullAuthDeps(t)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /setup: code=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()

	// Guard the premise: if the join form ever stops being htmx-driven, this
	// test should be re-thought rather than silently passing on a page that no
	// longer needs htmx at all.
	if !strings.Contains(body, `hx-post="/api/setup/join"`) {
		t.Fatal("setup page no longer has the htmx-driven join form; " +
			"re-evaluate this test and scripts/ci/guard-htmx-loaded.sh")
	}
	// Assert a real <script src=...>, not a bare mention: this file's own
	// explanatory comment names the guard script, so a substring check on
	// "htmx.min.js" alone could go vacuous on an innocent comment edit.
	if !regexp.MustCompile(`<script[^>]*src="[^"]*htmx\.min\.js`).MatchString(body) {
		t.Error("setup page uses hx-post for the join form but never loads htmx.min.js — " +
			"the Join button will silently do nothing (ut-docs#344)")
	}
	// htmx 1.9 discards the response body on a non-2xx status, and every
	// failure of /api/setup/join answers 502, so without this listener the
	// whole error path renders nothing at all. e2e/tests/login.spec.ts proves
	// the behaviour in a real browser; this just pins the wiring in place.
	if !strings.Contains(body, "htmx:beforeSwap") {
		t.Error("setup page has no htmx:beforeSwap handler — a failed join (502) " +
			"would render nothing at all (ut-docs#344)")
	}
	// The live region the swap targets must exist, or a working htmx post
	// would still show the operator nothing.
	if !strings.Contains(body, `id="setup-join-msg"`) {
		t.Error("setup page is missing the #setup-join-msg target the join form swaps into")
	}
}

// ut-docs#1125: the language step's core-locale buttons must show a native
// name, never a bare code — a non-technical shop owner doesn't know "fa" is
// فارسی. Pins both directions: the native names are present, and none of the
// bare codes appear as a standalone button label (regex anchored on the href
// this wizard actually renders, so it can't false-positive on the codes'
// other legitimate uses in the page, e.g. lang= query values or the
// data-detected-lang attribute).
func TestSetupWizardLanguageStepShowsNativeNamesNotBareCodes(t *testing.T) {
	withOSLocale(t, "", "")
	mux, _, _ := newFullAuthDeps(t)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /setup: code=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()

	for _, want := range []string{"العربية", "English", "فارسی", "Türkçe"} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /setup body missing native language name %q", want)
		}
	}
	for _, code := range []string{"ar", "en", "fa", "tr"} {
		if regexp.MustCompile(`\?lang=` + code + `">` + code + `</a>`).MatchString(body) {
			t.Errorf("GET /setup still renders bare locale code %q as a button label", code)
		}
	}
	// The no-flag decision (ut-docs#1125's own recorded research: a language
	// isn't a country) — guard against a future edit reaching for an emoji
	// flag on this same row instead of nativelocalename.
	if regexp.MustCompile(`setup-langs[\s\S]*?[\x{1F1E6}-\x{1F1FF}]`).MatchString(body) {
		t.Error("GET /setup language step renders a flag emoji — recorded decision on ut-docs#1125 is native name only, no flag")
	}
}

// ut-docs#4731: step 1's language choice is a drop-down, not a row of
// buttons, and the till's current locale (the system language on a first
// run) is the preselected option.
func TestSetupWizardLanguageStepIsADropDownWithCurrentLocaleSelected(t *testing.T) {
	withOSLocale(t, "", "")
	mux, _, _ := newFullAuthDeps(t)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup?lang=tr", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /setup?lang=tr: code=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()

	if !strings.Contains(body, `id="setup-language"`) {
		t.Fatal("setup step 1 has no #setup-language drop-down")
	}
	if !regexp.MustCompile(`<option value="tr" selected>Türkçe</option>`).MatchString(body) {
		t.Error("the current locale (tr) is not the preselected option")
	}
	// A locale that isn't bundled (and has no pack yet) must not leave the
	// browser to preselect the first option (ar): English is the fallback.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup?lang=zz", nil))
	if !strings.Contains(rec.Body.String(), `<option value="en" selected>`) {
		t.Error("an unsupported locale does not fall back to a preselected English option")
	}
	if regexp.MustCompile(`class="btn[^"]*" href="/setup\?lang=`).MatchString(body) {
		t.Error("setup step 1 still renders language buttons next to the drop-down")
	}
}

// The manual pairing-code textbox's placeholder used to be the raw wire
// shape (`{"token":"…","url":"http://…"}`) — a shop owner is never going to
// hand-type or recognise that, and the screen's own copy already says
// "scan or paste the code here", implying the QR/scan path is the real
// primary route. The sibling settings-page join form (tills.html) already
// uses the friendly "tills.join_code_ph" key (now "Code shown on the main
// till (e.g. K7P-4XQ)", ut-docs#3219); this page just never got the same treatment
// (ut-docs#1179, reported on a real Pi 5 second-till setup).
func TestSetupJoinCodeFieldHasNoRawJSONPlaceholder(t *testing.T) {
	withOSLocale(t, "", "")
	mux, _, _ := newFullAuthDeps(t)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /setup: code=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()

	if strings.Contains(body, `{&#34;token&#34;`) || strings.Contains(body, `{"token"`) {
		t.Error("setup page's join-code field still shows the raw pairing-token JSON shape " +
			"as its placeholder — an operator can't hand-type or recognise that (ut-docs#1179)")
	}
	// Same non-technical hint the settings-page join form (tills.html) already
	// uses, so both screens read consistently.
	// ut-docs#3219: the hint now names the short code's shape.
	if !strings.Contains(body, `name="code" placeholder="Code shown on the main till (e.g. K7P-4XQ)"`) {
		t.Error("setup page's join-code field should use the same friendly placeholder " +
			`as tills.html ("tills.join_code_ph"), not a technical one (ut-docs#1179)`)
	}
}

// POST /api/setup/join is middleware-exempt (internal/auth/middleware.go), so
// the ONLY thing stopping an unauthenticated stranger from re-enrolling a
// live till — wiping it and pulling another shop's whole database over the
// top — is its NeedsFirstBoot gate. That gate had no test at all; the sibling
// /api/sync/join is well covered, but it is a different handler with a
// different guard (manager-or-admin), so it proves nothing about this one.
func TestSetupJoinRefusedOnceAnOperatorExists(t *testing.T) {
	mux, svc, d := newFullAuthDeps(t)
	// The shared harness mounts auth/setup/settings only; the join endpoint
	// lives with the sync routes. Mount them here rather than widening the
	// harness, so no other test's route table changes.
	registerSyncAPI(mux, d)

	// While it is genuinely first boot, the endpoint is reachable: a garbage
	// code gets past the gate and fails on its own merits (502), rather than
	// being redirected away.
	rec := postForm(mux, "/api/setup/join", url.Values{"code": {"nonsense"}}, nil)
	if rec.Code == http.StatusSeeOther {
		t.Fatalf("join was redirected during first boot; the wizard's join step is unreachable")
	}

	// Complete first boot: an operator with a PIN is what closes the window.
	id, err := svc.Repo().CreateUser(t.Context(), "boss", "Boss", "admin")
	if err != nil {
		t.Fatal(err)
	}
	hash, _ := auth.HashPIN("2468")
	if err := svc.Repo().SetUserPIN(t.Context(), id, hash); err != nil {
		t.Fatal(err)
	}

	// Now it must refuse — no enrolment, just a redirect to the login screen.
	rec = postForm(mux, "/api/setup/join", url.Values{"code": {"nonsense"}}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("join after first boot: code=%d loc=%q, want 303 -> /login (an unauthenticated "+
			"caller must not be able to re-enrol a configured till)",
			rec.Code, rec.Header().Get("Location"))
	}
}

// ut-docs#660: the wizard's country list comes from country_settings, not a
// compile-time slice — an operator-added country (no seeded NameKey) must
// show up, falling back to its raw code since {{ T "" }} would render
// nothing.
func TestSetupWizardRendersAdminAddedCountry(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	repo := data.NewCountrySettingsRepo(d.Db)
	if err := repo.Upsert(t.Context(), data.CountrySetting{
		Code: "ZZ", Currency: "ZZZ", TaxRateBP: 500, TaxInclusive: true,
		ArchiveMinDays: data.GlobalArchiveMinDays,
	}); err != nil {
		t.Fatalf("seed custom country: %v", err)
	}

	rec := getSetup(mux, "?lang=en", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /setup?lang=en: code=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `value="ZZ"`) {
		t.Fatalf("GET /setup?lang=en body missing the admin-added ZZ option:\n%s", body)
	}
	if !strings.Contains(body, `data-currency="ZZZ"`) {
		t.Errorf("ZZ option missing its currency prefill data")
	}
	// No NameKey was seeded for this operator-added country — the option's
	// visible label must fall back to the raw code rather than rendering
	// {{ T "" }} (empty/garbage).
	if !regexp.MustCompile(`value="ZZ"[^>]*>ZZ<`).MatchString(body) {
		t.Errorf("ZZ option should render its own code as the label when it has no NameKey:\n%s", body)
	}
}

// An admin's edit to a builtin country's tax rate (via Settings → Country
// settings, #659) must reach the wizard's prefill — the whole point of
// #660 moving the wizard off the hardcoded slice.
func TestSetupWizardPrefillsAdminEditedCountry(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	repo := data.NewCountrySettingsRepo(d.Db)
	gb, ok, err := repo.Get(t.Context(), "GB")
	if err != nil || !ok {
		t.Fatalf("seeded GB missing: ok=%v err=%v", ok, err)
	}
	gb.TaxRateBP = 2150 // 21.5% -- edited away from the seeded 20%
	if err := repo.Upsert(t.Context(), gb); err != nil {
		t.Fatalf("edit GB: %v", err)
	}

	withOSLocale(t, "en_GB.UTF-8", "Europe/London")
	rec := getSetup(mux, "?lang=en", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /setup?lang=en: code=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	// 2150bp prefills exactly 21.5 — no whole-percent rounding since
	// ut-docs#3259.
	for _, want := range []string{"country: 'GB'", "currency: 'GBP'", "tax: '21.5'"} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /setup?lang=en body missing %q after editing GB's tax rate — wizard is not reading country_settings:\n%s", want, body)
		}
	}
	if strings.Contains(body, "tax: '20'") {
		t.Errorf("GET /setup?lang=en still prefills GB's stale 20%% rate — wizard is reading a stale/cached source, not country_settings")
	}
}

// Review finding N2: a country_settings read failure must degrade to the
// builtin defaults, not take down first boot entirely — every OTHER
// failure in this same handler (locale persist, restore prompt, plugin
// install, demo seed) already follows this "never block the wizard"
// posture, and a shop with no till yet has no recovery path if this one
// screen 500s.
func TestSetupWizardCountrySettingsReadFailureFallsBackToBuiltins(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	if _, err := d.Db.Exec(`DROP TABLE country_settings`); err != nil {
		t.Fatalf("drop country_settings to simulate a read failure: %v", err)
	}

	rec := getSetup(mux, "?lang=en", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /setup?lang=en with country_settings unreadable: code=%d, want 200 (graceful fallback) body=%s",
			rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	// The builtin GB default (20%, GBP) — same values setupCountries used to
	// hardcode pre-#660 — must still be offered.
	if !strings.Contains(body, `value="GB"`) || !strings.Contains(body, `data-currency="GBP"`) || !strings.Contains(body, `data-tax="20"`) {
		t.Fatalf("GET /setup?lang=en should still offer the builtin GB option when country_settings can't be read:\n%s", body)
	}
}

// ut-docs#3096: the shop name is required. A blank or placeholder name
// ("My Store" — what migration 001 seeds — the cloud's "Universal Till
// store", or the step's own "My Shop" placeholder text) is refused before
// anything is saved, and the wizard re-opens on the shop-name step (4) with
// both names the operator typed echoed back.
func TestSetupWizardRefusesBlankOrPlaceholderStoreName(t *testing.T) {
	for _, name := range []string{"", "   ", "My Store", " my store ", "Universal Till store", "My Shop"} {
		t.Run(name, func(t *testing.T) {
			mux, svc, d := newFullAuthDeps(t)
			rec := postForm(mux, "/api/setup", url.Values{
				"pin": {"2468"}, "pin_confirm": {"2468"},
				"country": {"GB"}, "currency": {"GBP"}, "tax_rate_pct": {"20"},
				"store_name": {name}, "till_name": {"Front counter"}, "city": {"Leeds"},
			}, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("code=%d loc=%q, want a 200 wizard re-render", rec.Code, rec.Header().Get("Location"))
			}
			body := rec.Body.String()
			if !strings.Contains(body, "Enter your shop") {
				t.Errorf("re-render lacks the setup.error.store_name_required message: %s", body)
			}
			if !strings.Contains(body, "step: 4,") {
				t.Error("re-render must open on the shop-name step (4)")
			}
			if name != "" && strings.Contains(body, `value="`+name+`"`) {
				t.Errorf("re-render echoes the refused name %q back into the field", name)
			}
			if !strings.Contains(body, `value="Front counter"`) {
				t.Error("re-render must echo the till name the operator typed")
			}
			if sessionCookie(rec) != "" {
				t.Fatal("a refused wizard submit must not sign anyone in")
			}
			if fb, _ := svc.NeedsFirstBoot(t.Context()); !fb {
				t.Fatal("a refused wizard submit must leave the till in first-boot state")
			}
			if done, _, _ := d.Settings.Get(t.Context(), "setup.completed"); done == "true" {
				t.Fatal("a refused wizard submit must not mark setup completed")
			}
			if tn, ok, _ := d.Settings.Get(t.Context(), "till.name"); ok && tn == "Front counter" {
				t.Fatal("a refused wizard submit must not save the till name")
			}
		})
	}
}

// A PIN error re-render keeps the shop name the operator already typed on
// step 4. Before ut-docs#3096 it was dropped, so fixing the PIN and
// finishing silently left the shop called "My Store".
func TestSetupWizardPINErrorRerenderKeepsStoreName(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	rec := postForm(mux, "/api/setup", url.Values{
		"pin": {"2468"}, "pin_confirm": {"8642"},
		"store_name": {"Corner Café"}, "till_name": {"Bar"}, "city": {"Leeds"},
	}, nil)
	body := rec.Body.String()
	for _, want := range []string{`value="Corner Café"`, `value="Bar"`} {
		if !strings.Contains(body, want) {
			t.Errorf("PIN-error re-render lacks %s", want)
		}
	}
}

// ut-docs#3259: a fractional country rate (Switzerland's 8.1 %, 810 bp)
// prefills the wizard exactly — it used to round to a whole 8 % — and
// posting it back stores store.tax_rate "8.1" and 810 bp live.
func TestSetupWizardFractionalTaxRate(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	repo := data.NewCountrySettingsRepo(d.Db)
	gb, ok, err := repo.Get(t.Context(), "GB")
	if err != nil || !ok {
		t.Fatalf("seeded GB missing: ok=%v err=%v", ok, err)
	}
	gb.TaxRateBP = 810
	if err := repo.Upsert(t.Context(), gb); err != nil {
		t.Fatalf("edit GB: %v", err)
	}

	withOSLocale(t, "en_GB.UTF-8", "Europe/London")
	rec := getSetup(mux, "?lang=en", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /setup?lang=en: code=%d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"tax: '8.1'", `value="GB" data-currency="GBP" data-tax="8.1"`} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /setup body missing %q", want)
		}
	}

	rec = postForm(mux, "/api/setup", url.Values{
		"pin": {"2468"}, "pin_confirm": {"2468"},
		"country": {"GB"}, "currency": {"GBP"}, "tax_rate_pct": {"8.1"},
		"store_name": {"Corner Shop"},
		"till_name":  {"Till 1"}, "city": {"Leeds"},
	}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("wizard setup: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if v, _, _ := d.Settings.Get(t.Context(), common.KeyTaxRate); v != "8.1" {
		t.Fatalf("store.tax_rate = %q, want %q", v, "8.1")
	}
	if got := d.CurrentState().TaxRateBP; got != 810 {
		t.Fatalf("live TaxRateBP = %d, want 810", got)
	}
}

// ut-docs#4259: finishing the wizard gives the new shop one gift voucher
// item, named in the shop's language; a refused submission creates none.
func TestSetupWizardSeedsGiftVoucherItemInShopLanguage(t *testing.T) {
	voucherItems := func(t *testing.T, d *common.Deps) []string {
		t.Helper()
		rows, err := d.Db.Query(`SELECT name FROM items WHERE item_type = 'gift_voucher' AND is_active = 1 AND stock_untracked = 1`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var names []string
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				t.Fatal(err)
			}
			names = append(names, n)
		}
		return names
	}
	for _, c := range []struct{ country, currency, rate, want string }{
		{"GB", "GBP", "20", "Gift voucher"},
		{"AE", "AED", "5", "قسيمة هدية"},
	} {
		t.Run(c.country, func(t *testing.T) {
			mux, _, d := newFullAuthDeps(t)
			rec := postForm(mux, "/api/setup", url.Values{
				"pin": {"2468"}, "pin_confirm": {"2468"}, "store_name": {"Test Shop"}, "till_name": {"Till 1"}, "city": {"Leeds"},
				"country": {c.country}, "currency": {c.currency}, "tax_rate_pct": {c.rate},
			}, nil)
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("wizard setup: code=%d body=%s", rec.Code, rec.Body.String())
			}
			if got := voucherItems(t, d); len(got) != 1 || got[0] != c.want {
				t.Fatalf("gift voucher items = %q, want [%q]", got, c.want)
			}
		})
	}
	t.Run("a refused submission seeds nothing", func(t *testing.T) {
		mux, _, d := newFullAuthDeps(t)
		rec := postForm(mux, "/api/setup", url.Values{
			"pin": {"2468"}, "pin_confirm": {"1357"}, "store_name": {"Test Shop"}, "till_name": {"Till 1"}, "city": {"Leeds"},
			"country": {"GB"}, "currency": {"GBP"}, "tax_rate_pct": {"20"},
		}, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("mismatched PIN: code=%d, want the wizard re-rendered", rec.Code)
		}
		if got := voucherItems(t, d); len(got) != 0 {
			t.Fatalf("gift voucher items after a refused submission = %q", got)
		}
	})
}

// ut-docs#5774: the wizard's shop-name cap is config.MaxStoreNameRunes (the
// Settings and ut-cloud limit), counted in runes, not bytes.
func TestSetupWizardShopNameLimitMatchesConfig(t *testing.T) {
	limit := config.MaxStoreNameRunes
	cases := []struct {
		name    string
		store   string
		refused bool
	}{
		{"max ASCII runes", strings.Repeat("a", limit), false},
		{"max multibyte runes", strings.Repeat("é", limit), false},
		{"over max", strings.Repeat("a", limit+1), true},
		{"over max multibyte", strings.Repeat("é", limit+1), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mux, svc, d := newFullAuthDeps(t)
			rec := postForm(mux, "/api/setup", url.Values{
				"pin": {"2468"}, "pin_confirm": {"2468"},
				"country": {"GB"}, "currency": {"GBP"}, "tax_rate_pct": {"20"},
				"store_name": {tc.store}, "till_name": {"Front"}, "city": {"Leeds"},
			}, nil)
			fb, _ := svc.NeedsFirstBoot(t.Context())
			sn, _, _ := d.Settings.Get(t.Context(), "store.name")
			if tc.refused {
				if rec.Code != http.StatusOK || !fb || sn == tc.store {
					t.Fatalf("code=%d firstBoot=%v: want refusal with nothing persisted", rec.Code, fb)
				}
				return
			}
			if fb || sn != tc.store {
				t.Fatalf("code=%d firstBoot=%v saved=%d runes: want accepted", rec.Code, fb, len([]rune(sn)))
			}
		})
	}
}

func TestShopNameInputsCarryConfigMaxlength(t *testing.T) {
	withOSLocale(t, "", "") // an OS locale sends a fresh /setup to the language step first
	want := `name="store_name" maxlength="` + strconv.Itoa(config.MaxStoreNameRunes) + `"`
	mux, _, _ := newFullAuthDeps(t)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
		t.Errorf("GET /setup code=%d: body lacks %s", rec.Code, want)
	}
}

// wizardFormSection returns the markup of the wizard's own <form
// action="/api/setup"> so tests can assert on exactly what a browser submits.
func wizardFormSection(t *testing.T, body string) string {
	t.Helper()
	start := strings.Index(body, `<form method="post" action="/api/setup"`)
	if start < 0 {
		t.Fatalf("wizard form not found in body")
	}
	end := strings.Index(body[start:], "</form>")
	if end < 0 {
		t.Fatalf("wizard form is not closed")
	}
	return body[start : start+end]
}

// ut-docs#6929: native constraint attributes on an <input> inside the wizard
// form let the browser silently swallow the final submit when the invalid
// control sits in a hidden (x-show) step: Chromium cannot show a bubble on a
// non-focusable control, so "Start selling" did nothing at all (MS Store
// certification 10.1.2.10). Validation is JS + server only.
func TestSetupWizardPINStepStatesRuleAndNeverUsesNativeValidationOnWizardInputs(t *testing.T) {
	withOSLocale(t, "", "")
	mux, _, _ := newFullAuthDeps(t)
	body := getSetup(mux, "", "").Body.String()
	form := wizardFormSection(t, body)

	if !strings.Contains(form, `id="pin-rule"`) || !strings.Contains(form, "Use 4 to 8 digits, numbers only.") {
		t.Fatal("step 6 must state the PIN rule ('Use 4 to 8 digits, numbers only.') in an element with id=pin-rule")
	}
	for _, name := range []string{"pin", "pin_confirm"} {
		re := regexp.MustCompile(`<input[^>]*name="` + name + `"[^>]*>`)
		tag := re.FindString(form)
		if tag == "" {
			t.Fatalf("input %s not found", name)
		}
		if !strings.Contains(tag, `aria-required="true"`) {
			t.Errorf("input %s must carry aria-required=\"true\": %s", name, tag)
		}
		if !strings.Contains(tag, "pin-rule") {
			t.Errorf("input %s must be described by #pin-rule: %s", name, tag)
		}
	}
	banned := regexp.MustCompile(`(?i)\s(pattern|minlength|required|min|max|step)(=|\s|>)`)
	for _, tag := range regexp.MustCompile(`(?s)<input[^>]*>`).FindAllString(form, -1) {
		if banned.MatchString(tag) {
			t.Errorf("wizard <input> must not carry a native constraint attribute (silent hidden-step submit block): %s", tag)
		}
	}
}

func TestSetupWizardFormSubmitGuardIsWired(t *testing.T) {
	withOSLocale(t, "", "")
	mux, _, _ := newFullAuthDeps(t)
	body := getSetup(mux, "", "").Body.String()
	if !strings.Contains(body, `@submit="submit($event)"`) {
		t.Error(`wizard form must carry @submit="submit($event)"`)
	}
	if !strings.Contains(body, `aria-disabled`) || !strings.Contains(body, "setup.finish_busy") && !strings.Contains(body, "Setting up") {
		t.Error("finish button must expose a busy state (aria-disabled + 'Setting up…')")
	}
	if !strings.Contains(body, "This can take a few seconds. Please keep this window open.") {
		t.Error("busy hint text missing")
	}
	if strings.Contains(body, "data-server-error x-show") {
		t.Error("a plain GET /setup must render no server error element")
	}
}

func TestSetupWizardPINErrorRerenderLandsOnStep6WithItsBanner(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	cases := []struct {
		name, pin, confirm, msg string
	}{
		{"empty", "", "", "PIN must be 4–8 digits"},
		{"three digits", "123", "123", "PIN must be 4–8 digits"},
		{"mismatch", "2468", "8642", "PINs do not match"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := postForm(mux, "/api/setup", url.Values{"pin": {tc.pin}, "pin_confirm": {tc.confirm}}, nil)
			body := rec.Body.String()
			if rec.Code != http.StatusOK || !strings.Contains(body, tc.msg) {
				t.Fatalf("code=%d want 200 with %q", rec.Code, tc.msg)
			}
			if !strings.Contains(body, "step: 6") || !strings.Contains(body, "srvErrStep: 6") {
				t.Fatalf("re-render must open on step 6 with srvErrStep: 6")
			}
			if !strings.Contains(body, `x-show="srvErrStep === step"`) {
				t.Fatal("server banner must be step-scoped (x-show=\"srvErrStep === step\")")
			}
			if sessionCookie(rec) != "" {
				t.Fatal("no session cookie on a rejected submit")
			}
		})
	}
}

// ut-docs#6929: every persist step of POST /api/setup used to answer a bare
// text/plain "setup failed" 500, which the shell shows as a dead page. Each
// now re-renders the wizard banner on step 7 (Start selling, retry in place),
// and a retry after the fault clears must succeed.
func TestSetupWizardSaveFailureRendersWizardBannerOnStep7ForEveryPersistPath(t *testing.T) {
	const saveFailed = "Could not save your settings — please try again. If the PIN fields are empty, re-enter your PIN."
	validForm := func(extra url.Values) url.Values {
		f := url.Values{
			"pin": {"482913"}, "pin_confirm": {"482913"},
			"country": {"GB"}, "currency": {"GBP"}, "tax_rate_pct": {"20"},
			"store_name": {"Corner Shop"}, "till_name": {"Till 1"}, "city": {"Leeds"},
			"shop_type": {setupShopTypes[0]},
		}
		for k, v := range extra {
			f[k] = v
		}
		return f
	}
	cases := []struct {
		name    string
		form    url.Values
		trigger string // SQL that makes exactly that persist path fail
		drop    string
	}{
		{"currency confirmed", validForm(url.Values{"currency_touched": {"1"}}),
			`CREATE TRIGGER f BEFORE INSERT ON settings WHEN NEW.key = 'store.currency_confirmed' BEGIN SELECT RAISE(ABORT, 'boom'); END`, "f"},
		{"store.name", validForm(nil),
			`CREATE TRIGGER f BEFORE INSERT ON settings WHEN NEW.key = 'store.name' BEGIN SELECT RAISE(ABORT, 'boom'); END`, "f"},
		{"till.name", validForm(nil),
			`CREATE TRIGGER f BEFORE INSERT ON settings WHEN NEW.key = 'till.name' BEGIN SELECT RAISE(ABORT, 'boom'); END`, "f"},
		{"shop type", validForm(nil),
			`CREATE TRIGGER f BEFORE INSERT ON settings WHEN NEW.key = 'shop.type' BEGIN SELECT RAISE(ABORT, 'boom'); END`, "f"},
		{"setup.completed", validForm(nil),
			`CREATE TRIGGER f BEFORE INSERT ON settings WHEN NEW.key = 'setup.completed' BEGIN SELECT RAISE(ABORT, 'boom'); END`, "f"},
		{"ensure register", validForm(nil),
			`CREATE TRIGGER f BEFORE INSERT ON registers BEGIN SELECT RAISE(ABORT, 'boom'); END`, "f"},
		{"ensure admin", validForm(nil),
			`CREATE TRIGGER f BEFORE INSERT ON users BEGIN SELECT RAISE(ABORT, 'boom'); END`, "f"},
		{"set pin", validForm(nil),
			`CREATE TRIGGER f BEFORE UPDATE OF pin_hash ON users BEGIN SELECT RAISE(ABORT, 'boom'); END`, "f"},
		{"create session", validForm(nil),
			`CREATE TRIGGER f BEFORE INSERT ON sessions BEGIN SELECT RAISE(ABORT, 'boom'); END`, "f"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mux, svc, d := newFullAuthDeps(t)
			if tc.name == "ensure register" {
				// A migration may seed a register; the path only inserts when none exists.
				if _, err := d.Db.Exec(`DELETE FROM registers`); err != nil {
					t.Skipf("no honest seam: cannot empty registers: %v", err)
				}
			}
			if _, err := d.Db.Exec(tc.trigger); err != nil {
				t.Fatalf("install fault: %v", err)
			}
			rec := postForm(mux, "/api/setup", tc.form, nil)
			body := rec.Body.String()
			if rec.Code != http.StatusOK {
				t.Fatalf("code=%d want 200 wizard banner (not a bare 500); body=%q", rec.Code, body)
			}
			if body == "setup failed\n" || strings.TrimSpace(body) == "setup failed" {
				t.Fatal("bare 'setup failed' text page")
			}
			if !strings.Contains(body, `class="login-error"`) || !strings.Contains(body, saveFailed) {
				t.Fatalf("want wizard banner %q", saveFailed)
			}
			if !strings.Contains(body, "step: 7") || !strings.Contains(body, "srvErrStep: 7") {
				t.Fatal("save failure must re-render on step 7 with srvErrStep: 7")
			}
			if sessionCookie(rec) != "" {
				t.Fatal("no session cookie on a failed save")
			}
			// Retry safety: once the fault clears, the same submit completes.
			if _, err := d.Db.Exec(`DROP TRIGGER ` + tc.drop); err != nil {
				t.Fatalf("remove fault: %v", err)
			}
			if tc.name == "create session" {
				// The admin PIN is already stored, so the till is set up: a retry
				// is sent to /login, where that PIN works (nothing is lost).
				rec = postForm(mux, "/api/setup", tc.form, nil)
				if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
					t.Fatalf("retry after a session failure: code=%d loc=%q, want 303 /login", rec.Code, rec.Header().Get("Location"))
				}
				if _, _, err := svc.Login(t.Context(), "482913"); err != nil {
					t.Fatalf("the PIN set by the failed attempt must log in: %v", err)
				}
				return
			}
			if fb, _ := svc.NeedsFirstBoot(t.Context()); !fb {
				t.Fatal("a failed save must leave the till in first-boot state")
			}
			rec = postForm(mux, "/api/setup", tc.form, nil)
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/import?welcome=1" || sessionCookie(rec) == "" {
				t.Fatalf("retry: code=%d loc=%q cookie=%q body=%q", rec.Code, rec.Header().Get("Location"), sessionCookie(rec), rec.Body.String())
			}
		})
	}
}
