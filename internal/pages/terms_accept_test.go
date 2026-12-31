package pages

// ADR-0289 amendment 2026-12-31: a shop with no acceptance on record is asked
// to accept on its till: after a manager signs in, never over a sale.

import (
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/termsnotice"
)

func termsTestAsk() termsnotice.Notice {
	n, err := termsnotice.Clean(termsnotice.Notice{
		ID: termsnotice.AcceptVersion, Document: termsnotice.DocMerchantTerms, Version: termsnotice.AcceptVersion,
		Kind: termsnotice.KindAcceptance, EffectiveDate: "2025-03-01", URL: "https://universaltill.com/en-gb/legal/merchant-terms/",
		Texts:          map[string]termsnotice.Text{termsnotice.FallbackLang: {Title: "OLD TILL TITLE", Body: "OLD TILL BODY"}},
		AcceptRequired: true, DPAVersion: "dpa-v9.9", DPAURL: "https://universaltill.com/en-gb/legal/dpa/",
	})
	if err != nil || !n.AcceptRequired {
		panic("the test ask is not an ask")
	}
	return n
}

func askEntry(t *testing.T, d *common.Deps) termsnotice.Entry {
	t.Helper()
	return termsnotice.ParseState(nset(t, d, termsnotice.KeyState), "")[termsnotice.AcceptVersion]
}

func TestSettingsRowSaysThatTheTermsWaitToBeAccepted(t *testing.T) {
	full, _, d := newFullAuthDeps(t)
	t.Setenv("UT_AUTH", "on")
	_ = d.Settings.SetMany(t.Context(), map[string]string{termsnotice.KeyPulled: termsnotice.EncodePulled([]termsnotice.Notice{termsTestAsk()}, ""), "setup.completed": "true"})
	t.Cleanup(func() { termsnotice.Publish(nil, nil) })
	publishTermsNotices(t.Context(), d)
	body := html.UnescapeString(getAs(full, "/settings", &mgrUser).Body.String())
	en := readEN(t)
	if !strings.Contains(body, en["terms.accept.settings_row"]) || strings.Contains(body, en["terms.notice.settings_row"]) {
		t.Error("the Settings row must ask for the acceptance, not speak of a change")
	}
	locked := termsTestAsk()
	locked.Locked = true
	_ = d.Settings.Set(t.Context(), termsnotice.KeyPulled, termsnotice.EncodePulled([]termsnotice.Notice{locked}, ""))
	publishTermsNotices(t.Context(), d)
	body = html.UnescapeString(getAs(full, "/settings", &mgrUser).Body.String())
	if !strings.Contains(body, "Cloud service locked: accept the terms to unlock") || strings.Contains(body, en["terms.accept.settings_row"]) {
		t.Error("the Settings row does not say that the shop is locked")
	}
}

// The accept box in Settings names the agreement and links it (found on a
// fresh till, 2026-12-31: it named only the Merchant Terms).
func TestTheAcceptBoxInSettingsNamesTheAgreement(t *testing.T) {
	v := termsView(t.Context(), mustDeps(t), "de")
	if l, _ := v["label"].(string); !strings.Contains(l, "Data Processing Agreement") {
		t.Errorf("label = %q", l)
	}
	if u, _ := v["dpaUrl"].(string); u != "https://universaltill.com/de-de/legal/dpa/" {
		t.Errorf("agreement link = %q", u)
	}
}

func mustDeps(t *testing.T) *common.Deps {
	t.Helper()
	_, _, d := newFullAuthDeps(t)
	return d
}

// Accepted in Settings instead: the same question must not open again at the
// next sign-in, also when its page was never shown on this till.
func TestAcceptingInSettingsSettlesTheAsk(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	t.Setenv("UT_AUTH", "on")
	_ = newRegisteredTill(t, d)
	store := termsNoticeStore(d)
	_ = d.Settings.Set(t.Context(), termsnotice.KeyPulled, termsnotice.EncodePulled([]termsnotice.Notice{termsTestAsk()}, store))
	t.Cleanup(func() { termsnotice.Publish(nil, nil) })
	publishTermsNotices(t.Context(), d)
	if !termsnotice.Waiting() {
		t.Fatal("setup: no ask waits")
	}
	postForm(mux, "/api/enrol/terms", url.Values{"accept_terms": {"on"}}, &mgrUser)
	if termsnotice.Waiting() {
		t.Error("the till still asks after the acceptance in Settings")
	}
}

func askingTill(t *testing.T) (*http.ServeMux, *common.Deps, string) {
	t.Helper()
	mux, _, d := newFullAuthDeps(t)
	t.Setenv("UT_AUTH", "on")
	_ = newRegisteredTill(t, d)
	registerCloudConnect(mux, d, data.NewPOSRepo(d.Db))
	store := termsNoticeStore(d)
	_ = d.Settings.Set(t.Context(), termsnotice.KeyPulled, termsnotice.EncodePulled([]termsnotice.Notice{termsTestAsk()}, store))
	t.Cleanup(func() { termsnotice.Publish(nil, nil) })
	publishTermsNotices(t.Context(), d)
	return mux, d, store
}

func askedEntry(t *testing.T, d *common.Deps, store string) termsnotice.Entry {
	t.Helper()
	return termsnotice.ParseState(nset(t, d, termsnotice.KeyState), store)[termsnotice.AcceptVersion]
}

// Review of 2026-12-31: an acceptance given long ago, and now only "Send to
// the cloud" without a box. That press accepts nothing new, so it opens the
// page that asks.
func TestSendingAnOldAcceptanceDoesNotAnswerTheAsk(t *testing.T) {
	mux, d, store := askingTill(t)
	if err := enroll.RecordTermsAcceptance(t.Context(), d.Settings, "en"); err != nil {
		t.Fatal(err)
	}
	_ = d.Settings.Set(t.Context(), "marketplace.terms_accepted_at", "2026-11-20T09:00:00Z")
	for _, path := range []string{"/api/enrol/terms", "/api/enrol/claim-email"} {
		rec := postForm(mux, path, url.Values{"email": {"a@example.com"}}, &mgrUser)
		if got := rec.Header().Get("HX-Redirect"); !strings.HasPrefix(got, "/terms-notice?id="+termsnotice.AcceptVersion) {
			t.Errorf("%s leads to %q, body %s", path, got, rec.Body)
		}
	}
	if e := askedEntry(t, d, store); e.AcceptedAt != "" {
		t.Errorf("recorded without a tick: %+v", e)
	}
	if enroll.TermsSent(t.Context(), d.Settings) {
		t.Error("the old acceptance was sent")
	}
}

// The box on the page that connects the till to an account is the same
// acceptance as the one in Settings.
func TestAcceptingOnTheConnectPageSettlesTheAsk(t *testing.T) {
	mux, d, store := askingTill(t)
	postForm(mux, "/api/enrol/claim-email", url.Values{"accept_terms": {"on"}, "email": {"a@example.com"}}, &mgrUser)
	if e := askedEntry(t, d, store); termsnotice.Waiting() || e.AcceptedDPA != "dpa-v9.9" {
		t.Errorf("still asked (%v), entry %+v", termsnotice.Waiting(), e)
	}
}

// The box names both versions (legal read of 2026-12-31, C-3), and a press on
// a page that showed another agreement records nothing.
func TestTheAcceptBoxNamesBothVersionsAndTakesOnlyThem(t *testing.T) {
	mux, d, store := askingTill(t)
	if l, _ := termsView(t.Context(), d, "en")["label"].(string); !strings.Contains(l, termsnotice.AcceptVersion) || !strings.Contains(l, "dpa-v9.9") {
		t.Errorf("label = %q", l)
	}
	for _, path := range []string{"/api/enrol/terms", "/api/enrol/claim-email"} {
		rec := postForm(mux, path, url.Values{"accept_terms": {"on"}, "dpa_version": {"dpa-v9.8"}, "email": {"a@example.com"}}, &mgrUser)
		if !strings.Contains(rec.Body.String(), "error") {
			t.Errorf("%s answers %s", path, rec.Body)
		}
	}
	if e := askedEntry(t, d, store); e.AcceptedAt != "" || termsAlreadyAccepted(t.Context(), d) {
		t.Errorf("an agreement that was not shown was accepted: %+v", e)
	}
	if rec := getAs(mux, "/settings", &mgrUser); !strings.Contains(rec.Body.String(), `"dpa_version":"dpa-v9.9"`) && !strings.Contains(rec.Body.String(), `&#34;dpa_version&#34;:&#34;dpa-v9.9&#34;`) {
		t.Error("the Settings button does not say which agreement its page showed")
	}
}
