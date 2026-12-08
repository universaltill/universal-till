package pages

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

// ut-docs#7722 (ADR-0238 d6): Settings > Shop details "Use my current
// location". The browser reads the position once and posts it here; the till
// forwards it to ut-cloud with its own credential and answers with address
// fields. Nothing about the position is stored.

var cashierUser = auth.User{ID: "c1", Role: "cashier", DisplayName: "Cash"}

type locateAnswer struct {
	Data *struct {
		Street   string `json:"street"`
		Number   string `json:"number"`
		Postcode string `json:"postcode"`
		City     string `json:"city"`
	} `json:"data"`
	Error *struct {
		Code string `json:"code"`
	} `json:"error"`
}

// cloudFake serves ut-cloud's reverse route and remembers what it saw.
func cloudFake(t *testing.T, status int, body string) (*httptest.Server, *[]string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		seen = append(seen, r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(raw))
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func registerTill7722(d *common.Deps, endpoint string) {
	d.Cfg.Marketplace = config.MarketplaceConfig{EndpointURL: endpoint + "/api", StoreID: "store-7722", MerchantToken: "tok-7722", DeviceID: "dev-7722"}
}

func postLocate(mux *http.ServeMux, form url.Values, u *auth.User) *httptest.ResponseRecorder {
	return postForm(mux, "/api/settings/shop-details/locate", form, u)
}

func TestShopDetailsLocate_FillsAddressAndStoresNothing(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	srv, seen := cloudFake(t, 200, `{"data":{"street":"Market Street","house_number":"12","postcode":"LS1 4AB","city":"Leeds"},"error":null}`)
	registerTill7722(d, srv.URL)

	rec := postLocate(mux, url.Values{"lat": {"53.8008"}, "lon": {"-1.5491"}}, &mgrUser)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var a locateAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil || a.Data == nil {
		t.Fatalf("body %s (%v)", rec.Body.String(), err)
	}
	if a.Data.Street != "Market Street" || a.Data.Number != "12" || a.Data.Postcode != "LS1 4AB" || a.Data.City != "Leeds" {
		t.Errorf("answer = %+v", *a.Data)
	}
	if len(*seen) != 1 || !strings.HasPrefix((*seen)[0], "/api/v1/stores/geo/reverse Bearer tok-7722 ") ||
		!strings.Contains((*seen)[0], `"store_id":"store-7722"`) || !strings.Contains((*seen)[0], "53.8008") {
		t.Errorf("cloud saw %v", *seen)
	}
	if strings.Contains(rec.Body.String(), "53.8008") {
		t.Error("the position is echoed back")
	}
	// Nothing was saved: the lookup only fills the form for the manager.
	for _, k := range []string{shopdetails.KeyCity, shopdetails.KeyStreet, shopdetails.KeyPostcode} {
		if v := setting7720(t, d, k); v != "" {
			t.Errorf("%s was stored: %q", k, v)
		}
	}
	all, _ := d.Settings.All(t.Context())
	for k, v := range all {
		if strings.Contains(v, "53.8008") || strings.Contains(v, "-1.5491") {
			t.Errorf("setting %s holds the position", k)
		}
	}
}

func TestShopDetailsLocate_Refusals(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	srv, seen := cloudFake(t, 200, `{"data":{"city":"Leeds"}}`)

	// Not registered: no credential, no cloud call.
	rec := postLocate(mux, url.Values{"lat": {"1"}, "lon": {"2"}}, &mgrUser)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"unavailable"`) {
		t.Errorf("unregistered → %d %s", rec.Code, rec.Body.String())
	}
	registerTill7722(d, srv.URL)

	for name, form := range map[string]url.Values{
		"no lat":    {"lon": {"2"}},
		"no lon":    {"lat": {"1"}},
		"text":      {"lat": {"x"}, "lon": {"2"}},
		"lat range": {"lat": {"91"}, "lon": {"2"}},
		"lon range": {"lat": {"1"}, "lon": {"-181"}},
		"nan":       {"lat": {"NaN"}, "lon": {"2"}},
		"inf":       {"lat": {"1"}, "lon": {"+Inf"}},
		"lang bomb": {"lat": {"1"}, "lon": {"2"}, "lang": {strings.Repeat("x", 99)}},
	} {
		if rec := postLocate(mux, form, &mgrUser); rec.Code != http.StatusBadRequest {
			t.Errorf("%s → %d", name, rec.Code)
		}
	}
	if len(*seen) != 0 {
		t.Fatalf("a refused request reached the cloud: %v", *seen)
	}

	// "Send usage facts" off: nothing leaves the till.
	if err := d.Settings.SetMany(t.Context(), map[string]string{enroll.KeyStopped: "true"}); err != nil {
		t.Fatal(err)
	}
	if rec := postLocate(mux, url.Values{"lat": {"1"}, "lon": {"2"}}, &mgrUser); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("stopped → %d", rec.Code)
	}
	if len(*seen) != 0 {
		t.Fatalf("stopped till called the cloud: %v", *seen)
	}
}

func TestShopDetailsLocate_CloudAnswersMapToCodes(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		code   int
		want   string
	}{
		{404, `{"error":{"code":"no_address"}}`, http.StatusNotFound, "no_address"},
		{404, `{"error":{"code":"geo_disabled"}}`, http.StatusServiceUnavailable, "unavailable"},
		{429, `{"error":{"code":"rate_limited"}}`, http.StatusTooManyRequests, "busy"},
		{502, `{"error":{"code":"geo_upstream"}}`, http.StatusServiceUnavailable, "unavailable"},
	} {
		mux, _, d := newFullAuthDeps(t)
		srv, _ := cloudFake(t, c.status, c.body)
		registerTill7722(d, srv.URL)
		rec := postLocate(mux, url.Values{"lat": {"1"}, "lon": {"2"}}, &mgrUser)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), `"`+c.want+`"`) {
			t.Errorf("%d %s → %d %s", c.status, c.body, rec.Code, rec.Body.String())
		}
	}
}

func TestShopDetailsLocate_NeedsSettingsPermission(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	srv, seen := cloudFake(t, 200, `{"data":{"city":"Leeds"}}`)
	registerTill7722(d, srv.URL)
	if rec := postLocate(mux, url.Values{"lat": {"1"}, "lon": {"2"}}, &cashierUser); rec.Code != http.StatusForbidden {
		t.Errorf("cashier → %d", rec.Code)
	}
	if len(*seen) != 0 {
		t.Fatal("a cashier's request reached the cloud")
	}
}

func TestShopDetailsCard_OffersLocateOnlyWhenRegisteredAndNotStopped(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	r := httptest.NewRequest(http.MethodGet, "/settings", nil)
	if v := shopDetailsCardView(r, d, map[string]string{}); v["locate"] != false {
		t.Errorf("unregistered: locate = %v", v["locate"])
	}
	registerTill7722(d, "https://cloud.example")
	if v := shopDetailsCardView(r, d, map[string]string{}); v["locate"] != true {
		t.Errorf("registered: locate = %v", v["locate"])
	}
	if v := shopDetailsCardView(r, d, map[string]string{enroll.KeyStopped: "true"}); v["locate"] != false {
		t.Errorf("stopped: locate = %v", v["locate"])
	}
}

// F3 (review 2026-12-04): the Android and iOS shells have no native location
// permission yet, so the button must not be offered there (never show an
// action that cannot work) until the native cards land.
func TestShopDetailsCard_NoLocateInMobileShells(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	registerTill7722(d, "https://cloud.example")
	r := httptest.NewRequest(http.MethodGet, "/settings", nil)
	for _, ch := range []buildinfo.InstallChannel{buildinfo.ChannelPlay, buildinfo.ChannelAppStore} {
		restore := buildinfo.OverrideChannelForTest(ch)
		got := shopDetailsCardView(r, d, map[string]string{})["locate"]
		restore()
		if got != false {
			t.Errorf("channel %s: locate = %v, want false", ch, got)
		}
	}
	for _, ch := range []buildinfo.InstallChannel{buildinfo.ChannelSideload, buildinfo.ChannelDirect} {
		restore := buildinfo.OverrideChannelForTest(ch)
		got := shopDetailsCardView(r, d, map[string]string{})["locate"]
		restore()
		if got != true {
			t.Errorf("channel %s: locate = %v, want true", ch, got)
		}
	}
	restore := buildinfo.OverrideChannelForTest(buildinfo.ChannelPlay)
	defer restore()
	srv, seen := cloudFake(t, 200, `{"data":{"city":"Leeds"}}`)
	registerTill7722(d, srv.URL)
	mux, _, d2 := newFullAuthDeps(t)
	registerTill7722(d2, srv.URL)
	if rec := postLocate(mux, url.Values{"lat": {"1"}, "lon": {"2"}}, &mgrUser); rec.Code != http.StatusServiceUnavailable || len(*seen) != 0 {
		t.Errorf("play shell POST → %d, cloud calls %d", rec.Code, len(*seen))
	}
}

// The card renders the control only for a registered, not stopped till, with
// the legal text location-permission-v1 word for word (#7716 s.7), hidden
// until the page script finds the browser able.
func TestShopDetailsCard_RendersLocateControl(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	body := getAs(mux, "/settings", &mgrUser).Body.String()
	if strings.Contains(body, `id="shop-locate"`) {
		t.Error("an unregistered till must not offer the location button")
	}
	registerTill7722(d, "https://cloud.example")
	body = getAs(mux, "/settings", &mgrUser).Body.String()
	for _, want := range []string{
		`id="shop-locate"`, ` hidden `, `data-endpoint="/api/settings/shop-details/locate"`, `/public/shop-locate.js`,
		"Use my current location",
		"Use my current location: your device tells the till where it is, once. We send that position through our servers to an address lookup service to fill in the address fields below, which you can check and change. We do not keep your position, only the address you save. This needs an internet connection.",
		"Location is not available. Type the address instead.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("settings page lacks %q", want)
		}
	}
}
