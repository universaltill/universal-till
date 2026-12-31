package pages

import (
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

// ut-docs#7717 (city on step 2) and #7720 (the last step, tier-2 details with
// the ticked-by-default share box, Skip for now), ADR-0238 d1/d2.

func wizardForm7717(extra url.Values) url.Values {
	f := url.Values{
		"pin": {"2468"}, "pin_confirm": {"2468"},
		"country": {"GB"}, "currency": {"GBP"}, "tax_rate_pct": {"20"},
		"store_name": {"Corner Shop"}, "till_name": {"Front Counter"},
		"city": {"Leeds"},
	}
	for k, v := range extra {
		f[k] = v
	}
	return f
}

func TestSetupWizardSavesCity(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	rec := postForm(mux, "/api/setup", wizardForm7717(url.Values{"city": {"  Leeds  "}}), nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	if v, _, _ := d.Settings.Get(t.Context(), shopdetails.KeyCity); v != "Leeds" {
		t.Fatalf("store.city = %q, want Leeds", v)
	}
}

func TestSetupWizardRefusesBlankOrInvalidCity(t *testing.T) {
	for label, tc := range map[string]struct{ city, key string }{
		"blank": {"  ", "setup.error.city_required"},
		"bidi":  {"Leeds‮sdeel", "setup.error.city_invalid"},
		"long":  {strings.Repeat("a", 81), "setup.error.city_invalid"},
	} {
		t.Run(label, func(t *testing.T) {
			mux, svc, d := newFullAuthDeps(t)
			rec := postForm(mux, "/api/setup", wizardForm7717(url.Values{"city": {tc.city}}), nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("code=%d, want a 200 re-render", rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, "step: 2,") {
				t.Error("re-render must open on the country/city step (2)")
			}
			if !strings.Contains(body, template.HTMLEscapeString(httpx.T("en", tc.key))) {
				t.Errorf("re-render lacks %s", tc.key)
			}
			if fb, _ := svc.NeedsFirstBoot(t.Context()); !fb {
				t.Fatal("a refused city must save nothing")
			}
			if v, ok, _ := d.Settings.Get(t.Context(), shopdetails.KeyCity); ok {
				t.Fatalf("store.city saved %q", v)
			}
		})
	}
}

// A refusal on another step keeps the typed city.
func TestSetupWizardRerenderKeepsCity(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	rec := postForm(mux, "/api/setup", wizardForm7717(url.Values{"pin_confirm": {"1357"}, "city": {"Leeds"}}), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `name="city" value="Leeds"`) {
		t.Error("a PIN-mismatch re-render must keep the city")
	}
}

func TestSetupWizardCityNeverPrefilledOnGet(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	body := getSetup(mux, "?lang=en", "").Body.String()
	if !strings.Contains(body, `name="city" value=""`) {
		t.Errorf("GET /setup: the city field must start empty")
	}
}

// The details step, ticked: values saved, sharing on, notice version, audit
// with names only.
func TestSetupWizardSavesSharedDetails(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	rec := postForm(mux, "/api/setup", wizardForm7717(url.Values{
		"share_details_shown": {"1"}, "share_details": {"on"},
		"details_line1": {"Market Street"}, "details_phone": {"+44 113 496 0000"},
		"details_website": {"myshop.co.uk"},
	}), nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	get := func(k string) string { v, _, _ := d.Settings.Get(t.Context(), k); return v }
	for k, want := range map[string]string{
		shopdetails.KeyLine1: "Market Street", shopdetails.KeyPhone: "+44 113 496 0000",
		shopdetails.KeyWebsite: "https://myshop.co.uk", shopdetails.KeySharing: "on",
		shopdetails.KeyNoticeVersion: shopdetails.NoticeVersion,
	} {
		if got := get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if get(shopdetails.KeyChangedAt) == "" {
		t.Error("changed_at not recorded")
	}
	payload := lastAuditPayload(t, d, "shop_details_sharing_changed")
	for _, v := range []string{"Market Street", "+44", "myshop"} {
		if strings.Contains(payload, v) {
			t.Errorf("audit payload carries a value (%q): %s", v, payload)
		}
	}
	for _, n := range []string{`"line1"`, `"phone"`, `"website"`, `"on"`, shopdetails.NoticeVersion} {
		if !strings.Contains(payload, n) {
			t.Errorf("audit payload lacks %s: %s", n, payload)
		}
	}
	// Finishing marks notice v3 shown.
	if !enroll.NoticeShown(t.Context(), d.Settings) {
		t.Error("finishing the wizard did not mark checkin-notice-v3 shown")
	}
}

func TestSetupWizardUntickedDetailsStayLocal(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	rec := postForm(mux, "/api/setup", wizardForm7717(url.Values{
		"share_details_shown": {"1"}, "details_email": {"hello@example.com"},
	}), nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("code=%d", rec.Code)
	}
	get := func(k string) string { v, _, _ := d.Settings.Get(t.Context(), k); return v }
	if get(shopdetails.KeySharing) != "off" || get(shopdetails.KeyEmail) != "hello@example.com" {
		t.Fatalf("sharing=%q email=%q, want off and kept", get(shopdetails.KeySharing), get(shopdetails.KeyEmail))
	}
	if get(shopdetails.KeyWithdrawPending) != "" {
		t.Error("nothing was shared, so no withdrawal may be pending")
	}
}

// Skip for now disables the step: nothing posted, no decision recorded.
func TestSetupWizardSkippedDetailsRecordNothing(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	rec := postForm(mux, "/api/setup", wizardForm7717(nil), nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("code=%d", rec.Code)
	}
	for _, k := range append([]string{shopdetails.KeySharing, shopdetails.KeyNoticeVersion}, shopdetails.SettingKey("street")) {
		if v, ok, _ := d.Settings.Get(t.Context(), k); ok {
			t.Errorf("%s = %q after a skip, want unset", k, v)
		}
	}
	if n := auditCount(t, d.Db, "shop_details_sharing_changed"); n != 0 {
		t.Errorf("a skip wrote %d sharing audit rows", n)
	}
}

// An empty step with the box ticked is the same as Skip.
func TestSetupWizardEmptyDetailsRecordNothing(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	rec := postForm(mux, "/api/setup", wizardForm7717(url.Values{"share_details_shown": {"1"}, "share_details": {"on"}}), nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("code=%d", rec.Code)
	}
	if v, ok, _ := d.Settings.Get(t.Context(), shopdetails.KeySharing); ok {
		t.Errorf("sharing = %q, want unset", v)
	}
}

func TestSetupWizardRefusesBadDetailOnStep9(t *testing.T) {
	mux, svc, d := newFullAuthDeps(t)
	rec := postForm(mux, "/api/setup", wizardForm7717(url.Values{
		"share_details_shown": {"1"}, "share_details": {"on"},
		"details_line1": {"Market Street"}, "details_email": {"hello@"},
	}), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "step: 9,") {
		t.Error("re-render must open on the details step (9)")
	}
	if !strings.Contains(body, template.HTMLEscapeString(httpx.T("en", "setup.details.error.email"))) {
		t.Error("re-render lacks the email error")
	}
	for _, v := range []string{`value="Market Street"`, `value="hello@"`} {
		if !strings.Contains(body, v) {
			t.Errorf("re-render lost %s", v)
		}
	}
	if fb, _ := svc.NeedsFirstBoot(t.Context()); !fb {
		t.Fatal("a refused detail must save nothing")
	}
	if _, ok, _ := d.Settings.Get(t.Context(), shopdetails.KeyStreet); ok {
		t.Fatal("street saved despite the refusal")
	}
}

// The wizard renders the step order with 9 before 7, and the new step's
// share box is ticked by default with the legal notice beside it.
func TestSetupWizardRendersDetailsStep(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	body := getSetup(mux, "?lang=en", "").Body.String()
	for _, want := range []string{
		"seq: [10, 2, 3, 4, 5, 6, 9, 11, 7]",
		`data-step="9"`,
		`name="share_details" value="on"`,
		`name="share_details_shown" value="1"`,
		`type="tel"`, `type="email"`, `type="url"`,
		template.HTMLEscapeString(httpx.T("en", "setup.details.share_notice")),
		template.HTMLEscapeString(httpx.T("en", "setup.details.skip")),
		template.HTMLEscapeString(httpx.T("en", "registration.notice.v3.required")),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /setup lacks %q", want)
		}
	}
	if !strings.Contains(body, `name="share_details" value="on" checked`) {
		t.Error("the share box must be ticked by default")
	}
	// Tester, ut-docs#7720: step 9's type=email/url fields sit on a step that
	// is hidden by the time Finish is pressed. Without novalidate the browser
	// blocks the submit on a website typed without a scheme ("example.com",
	// which the till accepts and stores as https://example.com) with "An
	// invalid form control is not focusable" and Finish silently does nothing.
	// The wizard validates in JS and on the server, never natively (#6929).
	if !strings.Contains(body, `id="setup-form" novalidate`) {
		t.Error(`the wizard form must carry novalidate: native type=url/email checks block Finish on a hidden step`)
	}
}

// lastAuditPayload is the data_json of the newest audit row with action.
func lastAuditPayload(t *testing.T, d *common.Deps, action string) string {
	t.Helper()
	var js string
	if err := d.Db.QueryRow(`SELECT data_json FROM audit_log WHERE action = ? ORDER BY created_at DESC, rowid DESC LIMIT 1`, action).Scan(&js); err != nil {
		t.Fatalf("audit %q: %v", action, err)
	}
	return js
}
