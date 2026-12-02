package pages

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

// ut-docs#7717 (ADR-0238 d1): a till set up before the city step is asked
// once for its town or city through the "Name your shop" gate, with the
// same nudge rules: managers only, never the sale screen, fail open.

func TestNameShopGate_MissingCityRedirectsManagerOnly(t *testing.T) {
	h, d := gateFixture(t, "Corner Bakery", "Front")
	if err := d.Settings.Set(t.Context(), shopdetails.KeyCity, ""); err != nil {
		t.Fatal(err)
	}
	rec := serveGate(h, gateReq("GET", "/reports", nil), &mgrUser)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/name-shop?next=") {
		t.Fatalf("manager: code=%d loc=%q, want the gate", rec.Code, rec.Header().Get("Location"))
	}
	if rec := serveGate(h, gateReq("GET", "/reports", nil), &cashUser); rec.Code != 200 {
		t.Fatalf("cashier redirected: code=%d", rec.Code)
	}
	if rec := serveGate(h, gateReq("GET", "/", nil), &mgrUser); rec.Code != 200 {
		t.Fatalf("sale screen redirected: code=%d", rec.Code)
	}
}

func TestNameShopPage_AsksCityAndShowsNotice(t *testing.T) {
	mux, d := nameShopMux(t, "Corner Bakery", "Front")
	_ = d.Settings.Set(t.Context(), shopdetails.KeyCity, "")
	_ = d.Settings.Set(t.Context(), "store.country", "GB")
	body := getWithUser(mux, "/name-shop?next=%2Freports", &mgrUser).Body.String()
	for _, want := range []string{`name="city"`, "Where is your shop?", `data-testid="registration-notice"`, `data-testid="name-shop-country"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, gone := range []string{`name="store_name"`, `name="till_name"`} {
		if strings.Contains(body, gone) {
			t.Errorf("page asks %s, which is not missing", gone)
		}
	}
}

func TestNameShopPost_SavesCityMarksNoticeAndRedirects(t *testing.T) {
	mux, d := nameShopMux(t, "Corner Bakery", "Front")
	_ = d.Settings.Set(t.Context(), shopdetails.KeyCity, "")
	rec := postForm(mux, "/name-shop", url.Values{"next": {"/reports"}, "city": {"  Leeds "}}, &mgrUser)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/reports" {
		t.Fatalf("code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	if v, _, _ := d.Settings.Get(t.Context(), shopdetails.KeyCity); v != "Leeds" {
		t.Fatalf("store.city = %q", v)
	}
	if !enroll.NoticeShown(t.Context(), d.Settings) {
		t.Error("submitting the page must mark checkin-notice-v3 shown")
	}
	if shop, till, city, err := missingShopNames(t.Context(), d); err != nil || shop || till || city {
		t.Errorf("still missing: %v %v %v %v", shop, till, city, err)
	}
}

func TestNameShopPost_RefusesBadCity(t *testing.T) {
	mux, d := nameShopMux(t, "Corner Bakery", "Front")
	_ = d.Settings.Set(t.Context(), shopdetails.KeyCity, "")
	rec := postForm(mux, "/name-shop", url.Values{"next": {"/reports"}, "city": {"Leeds‮"}}, &mgrUser)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `data-testid="name-shop-city-error"`) {
		t.Fatalf("code=%d", rec.Code)
	}
	if v, _, _ := d.Settings.Get(t.Context(), shopdetails.KeyCity); v != "" {
		t.Fatalf("a refused city was saved: %q", v)
	}
}
