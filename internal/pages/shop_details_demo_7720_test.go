package pages

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

// ut-docs#7720 / #7717 on the public demo till (ADR-0113; review
// 2026-12-02). A demo till never registers or reports, and its Settings
// "Shop details" card says "we keep these details in our cloud", so a
// visitor must not be able to store a name, phone or email there, must not
// be nagged for them, and must not be asked for a city.

func TestDemoDeniesShopDetailsWrites(t *testing.T) {
	for _, p := range []string{
		"POST /api/settings/shop-details",
		"POST /api/settings/shop-details/dismiss-reminder",
	} {
		if !demoDeniedRoutes[p] || demoAllowedRoutes[p] {
			t.Errorf("%q must be denied in the demo: personal contact details are never typed into a public demo till", p)
		}
	}
	if !demoAllowedRoutes["GET /ui/shop-details-notice"] {
		t.Error("the banner poll must stay allowed (it answers empty in the demo), or every demo page shows a refusal in its mount")
	}
}

func demoDeps(t *testing.T, d *common.Deps) {
	t.Helper()
	cfg := config.Config{}
	if d.Cfg != nil {
		cfg = *d.Cfg
	}
	cfg.Demo = true
	prev := d.Cfg
	d.Cfg = &cfg
	t.Cleanup(func() { d.Cfg = prev })
}

func TestDemoShowsNoShopDetailsReminder(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	if err := d.Settings.SetMany(t.Context(), map[string]string{
		common.KeyStoreName: "Corner Shop", "till.name": "Front Counter", shopdetails.KeyCity: "Leeds",
		"setup.completed": "true", "setup.completed_at": "2020-01-01T00:00:00Z", // fixed-date:ok well in the past
	}); err != nil {
		t.Fatal(err)
	}
	poll := func() string {
		req := httptest.NewRequest(http.MethodGet, "/ui/shop-details-notice", nil)
		req.Header.Set("Referer", "http://till.local/reports")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, auth.WithUser(req, mgrUser))
		return strings.TrimSpace(rec.Body.String())
	}
	if poll() == "" {
		t.Fatal("fixture: a real till shows the banner here")
	}
	demoDeps(t, d)
	if body := poll(); body != "" {
		t.Fatalf("demo till shows the reminder (its dismissal is denied there): %q", body)
	}
}

func TestDemoNeverAsksForTheCity(t *testing.T) {
	h, d := gateFixture(t, "Corner Bakery", "Front")
	if err := d.Settings.Set(t.Context(), shopdetails.KeyCity, ""); err != nil {
		t.Fatal(err)
	}
	if rec := serveGate(h, gateReq("GET", "/reports", nil), &mgrUser); rec.Code != http.StatusSeeOther {
		t.Fatalf("fixture: a real till gates here, code=%d", rec.Code)
	}
	demoDeps(t, d)
	if rec := serveGate(h, gateReq("GET", "/reports", nil), &mgrUser); rec.Code != http.StatusOK {
		t.Fatalf("demo visitor sent to the city prompt: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
}
