package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#9054: the first setup itself asks for what a silent night update
// needs on Android; a till already set up is asked once.

func nightAskMux(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	_, _, d := newFullAuthDeps(t)
	t.Setenv("UT_AUTH", "on")
	mux := http.NewServeMux()
	registerNightUpdateAsk(mux, d)
	return mux, d
}

func nightNotice(mux *http.ServeMux, page string, user *auth.User) string {
	req := httptest.NewRequest(http.MethodGet, "/ui/night-update-notice", nil)
	req.Header.Set("HX-Current-URL", "http://127.0.0.1"+page)
	if user != nil {
		req = auth.WithUser(req, *user)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec.Body.String()
}

func TestNightUpdateNotice_OnlyForAManagerAwayFromASale(t *testing.T) {
	const mark = `data-testid="night-update-notice"`
	mux, _ := nightAskMux(t)
	body := nightNotice(mux, "/menu", &mgrUser)
	for _, want := range []string{mark, "Let this till update itself at night", "data-night-open", "data-night-info", "Allow restricted settings", "Later"} {
		if !strings.Contains(body, want) {
			t.Errorf("notice lacks %q:\n%s", want, body)
		}
	}
	for name, got := range map[string]string{
		"cashier":     nightNotice(mux, "/menu", &cashUser),
		"signed out":  nightNotice(mux, "/menu", nil),
		"sale screen": nightNotice(mux, "/", &mgrUser),
		"settings":    nightNotice(mux, "/settings", &mgrUser), // has its own entry
	} {
		if strings.TrimSpace(got) != "" {
			t.Errorf("%s: want nothing, got %s", name, got)
		}
	}

	for name, prep := range map[string]func(*common.Deps){
		"open sale": func(d *common.Deps) {
			d.Engine.AddLineWithModifiers(pos.BasketLine{SKU: "sku", Name: "Tea", Qty: 1, PriceCents: 100}, 1, nil)
		},
		"additional till": func(d *common.Deps) { _ = d.Settings.Set(t.Context(), "sync.primary_url", "http://10.0.0.2:8080") },
		"updates off":     func(d *common.Deps) { _ = d.Settings.Set(t.Context(), keyAutoUpdateEnabled, "false") },
	} {
		t.Run(name, func(t *testing.T) {
			mux, d := nightAskMux(t)
			prep(d)
			if got := nightNotice(mux, "/menu", &mgrUser); strings.TrimSpace(got) != "" {
				t.Errorf("want nothing, got %s", got)
			}
		})
	}
}

func TestNightUpdateNotice_DismissalIsRemembered(t *testing.T) {
	mux, _ := nightAskMux(t)
	const path = "/api/settings/night-update/dismiss"
	if rec := postForm(mux, path, url.Values{}, &cashUser); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier dismiss = %d, want 403", rec.Code)
	}
	if nightNotice(mux, "/menu", &mgrUser) == "" {
		t.Fatal("a refused dismissal hid the notice")
	}
	if rec := postForm(mux, path, url.Values{}, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("manager dismiss = %d, want 204", rec.Code)
	}
	if got := nightNotice(mux, "/menu", &mgrUser); strings.TrimSpace(got) != "" {
		t.Fatalf("notice came back after Later: %s", got)
	}
}

func TestSetupWizard_HasTheNightUpdateStep(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup?lang=en", nil))
	body := rec.Body.String()
	i := strings.Index(body, `data-step="10"`)
	if i < 0 {
		t.Fatal("no night update step in the wizard")
	}
	step := body[i : i+strings.Index(body[i:], "</section>")]
	for _, want := range []string{"Let this till update itself at night", "data-night-open", "data-night-info", "The switch is grey?", "App was denied access", "Allow restricted settings", "data-next", "Later"} {
		if !strings.Contains(step, want) {
			t.Errorf("step lacks %q", want)
		}
	}
	// Right after the language: Android may restart the app when a permission
	// changes, and nothing typed may be lost then.
	if !strings.Contains(body, "seq: [10, 2, 3, 4, 5, 6, 9, 11, 7]") || !strings.Contains(body, "(s === 10 && !this.night)") {
		t.Error("the step must come right after the language and be skipped where it does not apply")
	}
}

func TestSetupWizard_AskedInSetupIsNotAskedAgain(t *testing.T) {
	for asked, want := range map[string]string{"1": "true", "0": ""} {
		mux, _, d := newFullAuthDeps(t)
		rec := postForm(mux, "/api/setup", url.Values{
			"pin": {"2468"}, "pin_confirm": {"2468"}, "country": {"GB"}, "currency": {"GBP"}, "tax_rate_pct": {"20"},
			"store_name": {"Corner Shop"}, "till_name": {"Till 1"}, "city": {"Leeds"}, "night_update_asked": {asked},
		}, nil)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("setup = %d", rec.Code)
		}
		if v, _, _ := d.Settings.Get(t.Context(), "update.night_asked"); v != want {
			t.Errorf("asked=%s: update.night_asked = %q, want %q", asked, v, want)
		}
	}
}
