package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/selfupdate"
	"github.com/universaltill/universal-till/internal/updates"
)

// The one update popup (owner order 2026-12-31): GET /api/update/offer tells it
// what this till can do about a new version, for this person.

func getOffer(t *testing.T, d *common.Deps, user auth.User, query ...string) updateBoxOffer {
	t.Helper()
	mux := http.NewServeMux()
	registerUpdateAPI(mux, d)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, auth.WithUser(httptest.NewRequest(http.MethodGet, "/api/update/offer?lang=en&"+strings.Join(query, "&"), nil), user))
	if rec.Code != http.StatusOK {
		t.Fatalf("offer = %d: %s", rec.Code, rec.Body)
	}
	var out struct {
		Data  updateBoxOffer `json:"data"`
		Error any            `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Error != nil {
		t.Fatalf("envelope: %v %v", err, out.Error)
	}
	return out.Data
}

func stubBox(t *testing.T, goos string, offer powerOffer, st updates.Status) {
	t.Helper()
	sup := updateApplySupported
	t.Cleanup(func() { updateApplySupported = sup })
	updateApplySupported = func() bool { return false }
	a, b, c, l := autoUpdateGOOS, powerUpdateOfferFn, autoUpdateCurrent, updateBoxDownloadLink
	t.Cleanup(func() { autoUpdateGOOS, powerUpdateOfferFn, autoUpdateCurrent, updateBoxDownloadLink = a, b, c, l })
	autoUpdateGOOS = goos
	powerUpdateOfferFn = func(context.Context, *common.Deps) powerOffer { return offer }
	autoUpdateCurrent = func() updates.Status { return st }
	updateBoxDownloadLink = func() bool { return goos == "windows" }
}

func TestUpdateBoxOfferPerTill(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	avail := updates.Status{Latest: "9.9.9", Available: true}
	for _, c := range []struct {
		name, goos string
		offer      powerOffer
		st         updates.Status
		user       auth.User
		kind, via  string
		text       string
	}{
		{"manager, main till", "linux", powerOffer{Version: "9.9.9"}, avail, mgrUser, "install", "apply", "9.9.9"},
		{"additional till takes the main till's version", "linux", powerOffer{Version: "9.9.8", Replica: true}, avail, mgrUser, "install", "power", "9.9.8"},
		{"cashier keeps the Power panel's rule", "linux", powerOffer{Version: "9.9.9"}, avail, cashUser, "install", "power", "9.9.9"},
		{"Android", "android", powerOffer{}, avail, mgrUser, "android", "android", "Android asks"},
		{"portable Windows", "windows", powerOffer{}, avail, mgrUser, "download", "", "cannot install it by itself"},
		{"kiosk that cannot install", "linux", powerOffer{}, avail, mgrUser, "none", "", "available for this install"},
		{"up to date", "linux", powerOffer{}, updates.Status{Latest: "1.0.0"}, mgrUser, "none", "", "up to date"},
		{"file not there yet", "darwin", powerOffer{}, updates.Status{Latest: "9.9.9", NotReady: true}, mgrUser, "none", "", "not ready for this computer"},
		{"never looked, no internet", "linux", powerOffer{}, updates.Status{}, mgrUser, "none", "", "Could not reach the update server"},
	} {
		t.Run(c.name, func(t *testing.T) {
			stubBox(t, c.goos, c.offer, c.st)
			o := getOffer(t, d, c.user)
			if o.Kind != c.kind || o.Via != c.via || !strings.Contains(o.Text, c.text) {
				t.Errorf("offer = %+v, want kind %q via %q text %q", o, c.kind, c.via, c.text)
			}
			if (o.URL != "") != (c.kind == "download") {
				t.Errorf("url = %q for kind %q", o.URL, c.kind)
			}
			if o.Blocked != "" {
				t.Errorf("idle till reads as blocked: %q", o.Blocked)
			}
		})
	}
}

func TestUpdateBoxSaysWhyItMustWait(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	stubBox(t, "linux", powerOffer{Version: "9.9.9"}, updates.Status{Latest: "9.9.9", Available: true})
	d.Engine.AddLineWithModifiers(pos.BasketLine{SKU: "sku-1", Name: "Coffee", Qty: 1, PriceCents: 250}, 1, nil)
	if o := getOffer(t, d, mgrUser); o.Blocked != httpx.T("en", "power.refused.sale_open") {
		t.Errorf("open sale: blocked = %q", o.Blocked)
	}
	d.Engine.Reset()
	eodInFlight.Add(1)
	t.Cleanup(func() { eodInFlight.Add(-1) })
	if o := getOffer(t, d, mgrUser); o.Blocked != httpx.T("en", "power.refused.eod_running") {
		t.Errorf("blocked = %q", o.Blocked)
	}
	// An install that waits for the till to be free says so too.
	orig := updateProgressFn
	t.Cleanup(func() { updateProgressFn = orig })
	updateProgressFn = func() selfupdate.Progress { return selfupdate.Progress{Step: selfupdate.PhaseInstalling} }
	mux := http.NewServeMux()
	registerUpdateAPI(mux, d)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, auth.WithUser(httptest.NewRequest(http.MethodGet, "/api/update/status?lang=en", nil), mgrUser))
	if !strings.Contains(rec.Body.String(), `"waiting":"The update is ready, but something is still open`) {
		t.Errorf("status lacks the reason: %s", rec.Body)
	}
	if o := getOffer(t, d, mgrUser); !o.Active {
		t.Error("a running install must be reported, so the popup shows it instead of asking again")
	}
}

func TestUpdateBoxWaitsForAnOpenRefund(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	stubBox(t, "linux", powerOffer{Version: "9.9.9"}, updates.Status{Latest: "9.9.9", Available: true})
	if o := getOffer(t, d, mgrUser, "page=/refund/12"); o.Blocked != httpx.T("en", "update.box.refund_open") {
		t.Errorf("blocked = %q", o.Blocked)
	}
}

// The Power panel's "Update and close" keeps its own route and words.
func TestUpdateBoxPowerPanelThen(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	stubBox(t, "linux", powerOffer{Version: "9.9.9"}, updates.Status{Latest: "9.9.9", Available: true})
	if o := getOffer(t, d, mgrUser, "then=close"); o.Via != "power" || !strings.Contains(o.Text, "close the app") {
		t.Errorf("%+v", o)
	}
	if o := getOffer(t, d, mgrUser, "then=nonsense"); o.Via != "apply" {
		t.Errorf("unknown then: %+v", o)
	}
}

func TestUpdateBoxPINFollowsTheExistingRules(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	if err := d.Settings.Set(t.Context(), "security.power_pin", "on"); err != nil {
		t.Fatal(err)
	}
	avail := updates.Status{Latest: "9.9.9", Available: true}
	stubBox(t, "linux", powerOffer{Version: "9.9.9"}, avail)
	if o := getOffer(t, d, mgrUser); o.PIN {
		t.Error("a signed-in manager is not asked again")
	}
	if o := getOffer(t, d, cashUser); !o.PIN {
		t.Error("a cashier needs the manager PIN here")
	}
	stubBox(t, "android", powerOffer{}, avail)
	if o := getOffer(t, d, cashUser); !o.PIN {
		t.Error("Android: a cashier needs the manager PIN")
	}
	if err := d.Settings.Set(t.Context(), "display.mode", "self_order"); err != nil {
		t.Fatal(err)
	}
	if o := getOffer(t, d, mgrUser); !o.PIN {
		t.Error("Android self-order: the PIN stays mandatory")
	}
}

func TestUpdateBoxStoreBuildsGoThroughTheStore(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	stubBox(t, "android", powerOffer{Version: "9.9.9"}, updates.Status{Latest: "9.9.9", Available: true})
	for ch, want := range map[buildinfo.InstallChannel]string{buildinfo.ChannelPlay: "play", buildinfo.ChannelAppStore: "appstore"} {
		restore := buildinfo.OverrideChannelForTest(ch)
		o := getOffer(t, d, mgrUser)
		restore()
		if o.Kind != want || o.Via != "" || o.Version != "" {
			t.Errorf("%s: %+v", ch, o)
		}
		if (o.URL == playStoreURL) != (want == "play") {
			t.Errorf("%s: url %q", ch, o.URL)
		}
	}
}

func TestUpdateBoxOfferNeedsAPerson(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	mux := http.NewServeMux()
	registerUpdateAPI(mux, d)
	for _, u := range []*auth.User{nil, {ID: "k", Role: "kiosk"}, {ID: "b", Role: "board"}} {
		req := httptest.NewRequest(http.MethodGet, "/api/update/offer", nil)
		if u != nil {
			req = auth.WithUser(req, *u)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%+v = %d, want 403", u, rec.Code)
		}
	}
}

// Every place that offers an update opens the popup, and none carries its own
// confirm or progress any more.
func TestEveryUpdateOfferOpensTheOnePopup(t *testing.T) {
	for file, want := range map[string]int{
		"web/ui/layouts/base.html":              4, // installed / staged / Android / download chip
		"web/ui/pages/settings.html":            3, // banner, card, store builds
		"web/ui/partials/power_panel.html":      4, // Android, restart, close, turn off
		"web/ui/partials/main_till_status.html": 1,
		"web/ui/pages/notifications.html":       1,
		"internal/pages/update_api.go":          1, // "Check for updates" answer
		"internal/pages/setup_update_check.go":  1, // first setup
	} {
		b := readRepoFile(t, file)
		if n := strings.Count(b, "data-update-open"); n != want {
			t.Errorf("%s: %d openers, want %d", file, n, want)
		}
		for _, bad := range []string{`hx-post="/api/update/apply"`, "/api/setup/update-apply\" hx-", "utAndroidUpdater.install(", "fetch('/api/update/apply'"} {
			if strings.Contains(b, bad) {
				t.Errorf("%s still starts an update by itself: %s", file, bad)
			}
		}
	}
}
