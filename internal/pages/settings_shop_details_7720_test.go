package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

// ut-docs#7720 / #7717: Settings > Shop details edits the town or city and
// the tier-2 details with the share tick; unticking withdraws (ADR-0238 d2).

func shopDetailsForm(extra url.Values) url.Values {
	f := url.Values{"city": {"Leeds"}, "share_details_shown": {"1"}}
	for k, v := range extra {
		f[k] = v
	}
	return f
}

func setting7720(t *testing.T, d *common.Deps, k string) string {
	t.Helper()
	v, _, _ := d.Settings.Get(t.Context(), k)
	return v
}

func kick7720(d *common.Deps) chan struct{} {
	ch := make(chan struct{}, 1)
	d.CloudSyncNow = ch
	return ch
}

func kicked7720(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestShopDetailsSave_SharesAndRequestsCheckin(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	ch := kick7720(d)
	rec := postForm(mux, "/api/settings/shop-details", shopDetailsForm(url.Values{
		"share_details": {"on"}, "details_street": {"Market Street"}, "details_email": {"hello@example.com"},
	}), &mgrUser)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
	}
	for k, want := range map[string]string{
		shopdetails.KeyCity: "Leeds", shopdetails.KeyStreet: "Market Street", shopdetails.KeyEmail: "hello@example.com",
		shopdetails.KeySharing: "on", shopdetails.KeyNoticeVersion: shopdetails.NoticeVersion,
	} {
		if got := setting7720(t, d, k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if !kicked7720(ch) {
		t.Error("sharing must request a check-in now")
	}
	if !enroll.NoticeShown(t.Context(), d.Settings) {
		t.Error("saving the card must mark checkin-notice-v3 shown")
	}
	payload := lastAuditPayload(t, d, auditShopDetailsSharing)
	if strings.Contains(payload, "Market") || strings.Contains(payload, "hello@") {
		t.Errorf("audit payload carries values: %s", payload)
	}
}

func TestShopDetailsSave_UntickWithdraws(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	if err := d.Settings.SetMany(t.Context(), map[string]string{
		shopdetails.KeySharing: "on", shopdetails.KeyStreet: "Market Street", shopdetails.KeyCity: "Leeds",
	}); err != nil {
		t.Fatal(err)
	}
	ch := kick7720(d)
	rec := postForm(mux, "/api/settings/shop-details", shopDetailsForm(url.Values{"details_street": {"Market Street"}}), &mgrUser)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
	}
	if setting7720(t, d, shopdetails.KeySharing) != "off" || setting7720(t, d, shopdetails.KeyWithdrawPending) != "true" {
		t.Fatalf("sharing=%q withdraw=%q, want off/true", setting7720(t, d, shopdetails.KeySharing), setting7720(t, d, shopdetails.KeyWithdrawPending))
	}
	if setting7720(t, d, shopdetails.KeyStreet) != "Market Street" {
		t.Error("an untick keeps the till's own copy")
	}
	if !kicked7720(ch) {
		t.Error("a withdrawal must request a check-in now")
	}
	if !strings.Contains(lastAuditPayload(t, d, auditShopDetailsSharing), `"off"`) {
		t.Error("no audit row for the withdrawal")
	}
}

// Emptying every field of a shared set is a withdrawal too.
func TestShopDetailsSave_EmptyingSharedFieldsWithdraws(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	if err := d.Settings.SetMany(t.Context(), map[string]string{
		shopdetails.KeySharing: "on", shopdetails.KeyStreet: "Market Street",
	}); err != nil {
		t.Fatal(err)
	}
	rec := postForm(mux, "/api/settings/shop-details", shopDetailsForm(url.Values{"share_details": {"on"}}), &mgrUser)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
	}
	if setting7720(t, d, shopdetails.KeyWithdrawPending) != "true" || setting7720(t, d, shopdetails.KeyStreet) != "" {
		t.Fatalf("withdraw=%q street=%q", setting7720(t, d, shopdetails.KeyWithdrawPending), setting7720(t, d, shopdetails.KeyStreet))
	}
}

func TestShopDetailsSave_RefusesBadInputWithoutWriting(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	for name, form := range map[string]url.Values{
		"blank city":  {"city": {" "}, "share_details_shown": {"1"}},
		"bidi city":   shopDetailsForm(url.Values{"city": {"Leeds‮"}}),
		"bad phone":   shopDetailsForm(url.Values{"details_phone": {"call me"}}),
		"bad website": shopDetailsForm(url.Values{"details_website": {"ftp://x.example"}}),
	} {
		rec := postForm(mux, "/api/settings/shop-details", form, &mgrUser)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: code=%d, want 400", name, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Errorf("%s: Content-Type %q", name, ct)
		}
	}
	if v := setting7720(t, d, shopdetails.KeyCity); v != "" {
		t.Fatalf("a refused save wrote city %q", v)
	}
}

func TestShopDetailsSave_CashierNeedsElevation(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	rec := postForm(mux, "/api/settings/shop-details", shopDetailsForm(url.Values{"share_details": {"on"}, "details_street": {"Market Street"}}), &cashUser)
	if rec.Code == http.StatusNoContent {
		t.Fatal("a cashier saved shop details without a manager")
	}
	if setting7720(t, d, shopdetails.KeyStreet) != "" {
		t.Fatal("a cashier's post wrote a value")
	}
}

// The reminder banner: at most one, managers only, never on the sale
// screen, never while a shop-name nudge is active, never after a dismissal
// (persisted), never when the shop chose not to share.
func TestShopDetailsReminder(t *testing.T) {
	get := func(mux *http.ServeMux, referer string, u *auth.User) string {
		req := httptest.NewRequest(http.MethodGet, "/ui/shop-details-notice", nil)
		if referer != "" {
			req.Header.Set("Referer", "http://till.local"+referer)
		}
		if u != nil {
			req = auth.WithUser(req, *u)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("poll code=%d", rec.Code)
		}
		return rec.Body.String()
	}
	ready := map[string]string{
		common.KeyStoreName: "Corner Shop", "till.name": "Front Counter", shopdetails.KeyCity: "Leeds",
		"setup.completed": "true", "setup.completed_at": "2020-01-01T00:00:00Z", // fixed-date:ok well in the past
	}
	mux, _, d := newFullAuthDeps(t)
	if err := d.Settings.SetMany(t.Context(), ready); err != nil {
		t.Fatal(err)
	}
	if body := get(mux, "/reports", &mgrUser); !strings.Contains(body, `id="shop-details-notice"`) {
		t.Fatalf("manager on /reports: no banner: %q", body)
	}
	for name, tc := range map[string]struct {
		ref string
		u   *auth.User
	}{"cashier": {"/reports", &cashUser}, "sale screen": {"/", &mgrUser}, "settings": {"/settings", &mgrUser}} {
		if body := get(mux, tc.ref, tc.u); strings.TrimSpace(body) != "" {
			t.Errorf("%s: banner shown: %q", name, body)
		}
	}
	// Not the same day as setup ("Skip for now" is not nagged at once).
	_ = d.Settings.Set(t.Context(), keySetupCompletedAt, time.Now().UTC().Format(time.RFC3339))
	if body := get(mux, "/reports", &mgrUser); strings.TrimSpace(body) != "" {
		t.Error("banner shown within 24 hours of setup")
	}
	_ = d.Settings.Set(t.Context(), keySetupCompletedAt, "2020-01-01T00:00:00Z") // fixed-date:ok well in the past
	// A shop-name nudge wins.
	_ = d.Settings.Set(t.Context(), common.KeyStoreName, "My Store")
	if body := get(mux, "/reports", &mgrUser); strings.TrimSpace(body) != "" {
		t.Error("banner shown next to the shop-name nudge")
	}
	_ = d.Settings.Set(t.Context(), common.KeyStoreName, "Corner Shop")
	// Opted out: never asked again.
	_ = d.Settings.Set(t.Context(), shopdetails.KeySharing, "off")
	if body := get(mux, "/reports", &mgrUser); strings.TrimSpace(body) != "" {
		t.Error("banner shown to a shop that chose not to share")
	}
	_ = d.Settings.Set(t.Context(), shopdetails.KeySharing, "")
	// Dismissal is persisted.
	rec := postForm(mux, "/api/settings/shop-details/dismiss-reminder", url.Values{}, &mgrUser)
	if rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
		t.Fatalf("dismiss code=%d", rec.Code)
	}
	if setting7720(t, d, shopdetails.KeyReminderDismissedAt) == "" {
		t.Fatal("dismissal not stored")
	}
	if body := get(mux, "/reports", &mgrUser); strings.TrimSpace(body) != "" {
		t.Error("banner back after a dismissal")
	}
}

// The card renders for every session (elevation-wired), with the tick, the
// legal notice and the status line.
func TestSettingsRendersShopDetailsCard(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	_ = d.Settings.Set(t.Context(), shopdetails.KeyCity, "Leeds")
	req := httptest.NewRequest(http.MethodGet, "/settings", nil)
	req = auth.WithUser(req, mgrUser)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	for _, want := range []string{`id="settings-shop-details"`, `name="city" value="Leeds"`, `name="share_details" value="on" checked`, `hx-post="/api/settings/shop-details"`} {
		if !strings.Contains(body, want) {
			t.Errorf("settings lacks %q", want)
		}
	}
}
