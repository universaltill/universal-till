package enroll

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
)

// ut-docs#4717/#4720: the till sends the cloud-terms acceptance with the
// registration, only when the operator has accepted the current version.

func TestRegisterSendsTermsOnlyWhenAccepted(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		resetState()
		var got map[string]any
		srv := registerTestServer(t, &got)
		kv := newFakeKV()
		if err := RecordTermsAcceptance(context.Background(), kv, "de-AT"); err != nil {
			t.Fatalf("RecordTermsAcceptance: %v", err)
		}
		m := config.MarketplaceConfig{EndpointURL: srv.URL + "/api"}
		if err := register(context.Background(), m, "Corner Shop", kv, ""); err != nil {
			t.Fatalf("register: %v", err)
		}
		if got["terms_version"] != TermsVersion {
			t.Fatalf("terms_version = %v, want %q", got["terms_version"], TermsVersion)
		}
		if got["terms_locale"] != "de" {
			t.Fatalf("terms_locale = %v, want \"de\"", got["terms_locale"])
		}
	})
	t.Run("not accepted", func(t *testing.T) {
		resetState()
		var got map[string]any
		srv := registerTestServer(t, &got)
		m := config.MarketplaceConfig{EndpointURL: srv.URL + "/api"}
		if err := register(context.Background(), m, "Corner Shop", newFakeKV(), ""); err != nil {
			t.Fatalf("register: %v", err)
		}
		for _, k := range []string{"terms_version", "terms_locale"} {
			if _, ok := got[k]; ok {
				t.Fatalf("payload carries %s without an acceptance: %#v", k, got)
			}
		}
	})
	t.Run("empty locale omitted", func(t *testing.T) {
		resetState()
		var got map[string]any
		srv := registerTestServer(t, &got)
		kv := newFakeKV()
		if err := RecordTermsAcceptance(context.Background(), kv, ""); err != nil {
			t.Fatal(err)
		}
		m := config.MarketplaceConfig{EndpointURL: srv.URL + "/api"}
		if err := register(context.Background(), m, "Corner Shop", kv, ""); err != nil {
			t.Fatal(err)
		}
		if got["terms_version"] != TermsVersion {
			t.Fatalf("terms_version = %v", got["terms_version"])
		}
		if _, ok := got["terms_locale"]; ok {
			t.Fatalf("empty locale must not be sent: %#v", got)
		}
	})
}

func TestTermsURLMapsLocaleToRegionTaggedPath(t *testing.T) {
	for in, site := range map[string]string{
		"de": "de-de", "de-DE": "de-de", "de-AT": "de-de", "DE": "de-de", "de_CH": "de-de",
		"tr": "tr-tr", "tr-TR": "tr-tr",
		"en": "en-gb", "en-US": "en-gb", "ar": "en-gb", "fa": "en-gb", "": "en-gb", "xx": "en-gb",
	} {
		want := "https://universaltill.com/" + site + "/legal/merchant-terms/"
		if got := TermsURL(in); got != want {
			t.Errorf("TermsURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAcceptedTermsIgnoresAnOlderVersion(t *testing.T) {
	ctx := context.Background()
	kv := newFakeKV()
	if _, _, _, ok := AcceptedTerms(ctx, kv); ok {
		t.Fatal("fresh till reports accepted terms")
	}
	kv.m[keyTermsVersion] = "v0.0-old"
	kv.m[keyTermsLocale] = "de"
	kv.m[keyTermsAcceptedAt] = "2026-01-01T00:00:00Z"
	if _, _, _, ok := AcceptedTerms(ctx, kv); ok {
		t.Fatal("an older accepted version must not count")
	}
	before := time.Now().UTC().Add(-time.Second)
	if err := RecordTermsAcceptance(ctx, kv, "TR-tr"); err != nil {
		t.Fatal(err)
	}
	v, loc, at, ok := AcceptedTerms(ctx, kv)
	if !ok || v != TermsVersion || loc != "tr" {
		t.Fatalf("AcceptedTerms = %q %q %q %v", v, loc, at, ok)
	}
	ts, err := time.Parse(time.RFC3339, at)
	if err != nil || ts.Before(before) {
		t.Fatalf("accepted_at %q not a fresh RFC3339 time (%v)", at, err)
	}
	if kv.m[keyTermsVersion] != TermsVersion {
		t.Fatalf("stored version = %q", kv.m[keyTermsVersion])
	}
}

// ut-docs#4792: a till registered before the terms step (or via a plugin
// install) accepts later; the acceptance is sent to POST /v1/stores/terms.

// termsEndpoint fakes the cloud's terms endpoint, recording the request.
type termsEndpoint struct {
	calls  int
	auth   string
	ctype  string
	body   map[string]string
	status int
}

func newTermsEndpoint(t *testing.T, status int) (*httptest.Server, *termsEndpoint) {
	t.Helper()
	rec := &termsEndpoint{status: status}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/stores/terms", func(w http.ResponseWriter, r *http.Request) {
		rec.calls++
		rec.auth = r.Header.Get("Authorization")
		rec.ctype = r.Header.Get("Content-Type")
		_ = json.NewDecoder(r.Body).Decode(&rec.body)
		w.WriteHeader(rec.status)
		if rec.status == http.StatusOK {
			_, _ = w.Write([]byte(`{"data":{"store_id":"store-abc","terms_version":"` + TermsVersion + `","terms_locale":"de","accepted_at":"2026-10-22T10:00:00Z"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"error":{"code":"terms_version_unknown","message":"nope"}}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, rec
}

func termsCfg(url string) *config.Config {
	return &config.Config{Marketplace: config.MarketplaceConfig{
		EndpointURL: url + "/api", StoreID: "store-abc", MerchantToken: "tok-123",
	}}
}

func TestSendTermsAcceptanceSendsStoredAcceptanceAndSetsMarker(t *testing.T) {
	resetState()
	srv, rec := newTermsEndpoint(t, http.StatusOK)
	kv := newFakeKV()
	if err := RecordTermsAcceptance(context.Background(), kv, "de-AT"); err != nil {
		t.Fatal(err)
	}
	if TermsSent(context.Background(), kv) {
		t.Fatal("fresh acceptance reports sent")
	}
	if err := SendTermsAcceptance(context.Background(), termsCfg(srv.URL), kv); err != nil {
		t.Fatalf("SendTermsAcceptance: %v", err)
	}
	if rec.calls != 1 || rec.auth != "Bearer tok-123" || rec.ctype != "application/json" {
		t.Fatalf("request calls=%d auth=%q ctype=%q", rec.calls, rec.auth, rec.ctype)
	}
	want := map[string]string{"store_id": "store-abc", "terms_version": TermsVersion, "terms_locale": "de"}
	for k, v := range want {
		if rec.body[k] != v {
			t.Fatalf("body[%s] = %q, want %q (body %v)", k, rec.body[k], v, rec.body)
		}
	}
	if !TermsSent(context.Background(), kv) {
		t.Fatal("marker not set after a 200")
	}
}

func TestSendTermsAcceptanceRefusedKeepsMarkerUnset(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized} {
		resetState()
		srv, rec := newTermsEndpoint(t, status)
		kv := newFakeKV()
		_ = RecordTermsAcceptance(context.Background(), kv, "en")
		err := SendTermsAcceptance(context.Background(), termsCfg(srv.URL), kv)
		var he *RegisterHTTPError
		if err == nil || !errors.As(err, &he) || he.Status != status || rec.calls != 1 {
			t.Fatalf("status %d: err=%v calls=%d, want a *RegisterHTTPError", status, err, rec.calls)
		}
		if TermsSent(context.Background(), kv) {
			t.Fatalf("status %d: marker set on a refusal", status)
		}
	}
}

func TestSendTermsAcceptanceNotRegisteredMakesNoRequest(t *testing.T) {
	resetState()
	srv, rec := newTermsEndpoint(t, http.StatusOK)
	kv := newFakeKV()
	_ = RecordTermsAcceptance(context.Background(), kv, "en")
	cfg := termsCfg(srv.URL)
	cfg.Marketplace.StoreID, cfg.Marketplace.MerchantToken = "", ""
	if err := SendTermsAcceptance(context.Background(), cfg, kv); !errors.Is(err, ErrTillNotRegistered) {
		t.Fatalf("err = %v, want ErrTillNotRegistered", err)
	}
	if rec.calls != 0 {
		t.Fatalf("%d requests while unregistered", rec.calls)
	}
}

func TestSendTermsAcceptanceWithoutAcceptanceMakesNoRequest(t *testing.T) {
	resetState()
	srv, rec := newTermsEndpoint(t, http.StatusOK)
	kv := newFakeKV()
	if err := SendTermsAcceptance(context.Background(), termsCfg(srv.URL), kv); !errors.Is(err, ErrNoTermsAcceptance) {
		t.Fatalf("err = %v, want ErrNoTermsAcceptance", err)
	}
	if rec.calls != 0 {
		t.Fatalf("%d requests with nothing accepted", rec.calls)
	}
}

func TestRegisterSendingTermsSetsSentMarker(t *testing.T) {
	resetState()
	var got map[string]any
	srv := registerTestServer(t, &got)
	kv := newFakeKV()
	m := config.MarketplaceConfig{EndpointURL: srv.URL + "/api"}
	if err := register(context.Background(), m, "Corner Shop", kv, ""); err != nil {
		t.Fatal(err)
	}
	if TermsSent(context.Background(), kv) {
		t.Fatal("registration without terms set the sent marker")
	}
	resetState()
	_ = RecordTermsAcceptance(context.Background(), kv, "en")
	if err := register(context.Background(), m, "Corner Shop", kv, ""); err != nil {
		t.Fatal(err)
	}
	if !TermsSent(context.Background(), kv) {
		t.Fatal("registration that sent terms_version did not set the sent marker")
	}
}

// ut-docs#6449 (legal B3, C8): the till records the published identifier and
// links the published page; both are pinned so neither drifts silently.
func TestTermsVersionIsThePublishedIdentifier(t *testing.T) {
	if TermsVersion != "merchant-terms-v1.0" {
		t.Fatalf("TermsVersion = %q, want merchant-terms-v1.0", TermsVersion)
	}
	if got, want := TermsURL("en"), "https://universaltill.com/en-gb/legal/merchant-terms/"; got != want {
		t.Fatalf("TermsURL(en) = %q, want %q", got, want)
	}
	if got, want := TermsURLChromeless("de"), "https://universaltill.com/de-de/app/legal/merchant-terms/"; got != want {
		t.Fatalf("TermsURLChromeless(de) = %q, want %q", got, want)
	}
}

// A till that recorded the draft is asked again, and the old draft stays
// unsent.
func TestDraftAcceptanceIsAskedAgain(t *testing.T) {
	ctx := context.Background()
	kv := newFakeKV()
	kv.m[keyTermsVersion] = "v0.1-draft"
	kv.m[keyTermsLocale] = "en"
	kv.m[keyTermsAcceptedAt] = "2026-10-22T10:00:00Z"
	kv.m[keyTermsSentVersion] = "v0.1-draft"
	if _, _, _, ok := AcceptedTerms(ctx, kv); ok {
		t.Fatal("v0.1-draft acceptance must not count as merchant-terms-v1.0")
	}
	if TermsSent(ctx, kv) {
		t.Fatal("v0.1-draft sent marker must not count as sent")
	}
}

// The build-notice rule of ADR-0289 (termsnotice.ForBuild) reads the stored
// acceptance time to decide whether a till accepted before a new agreement
// version was published. It must be the LATEST acceptance: a till that
// accepted again after the publication day accepted the new version.
func TestTheStoredAcceptanceTimeIsTheLatestOne(t *testing.T) {
	ctx := context.Background()
	kv := newFakeKV()
	kv.m[keyTermsVersion] = TermsVersion
	kv.m[keyTermsAcceptedAt] = "2025-01-01T00:00:00Z" // the first acceptance
	if err := RecordTermsAcceptance(ctx, kv, "en-gb"); err != nil {
		t.Fatal(err)
	}
	_, _, at, ok := AcceptedTerms(ctx, kv)
	got, err := time.Parse(time.RFC3339, at)
	if !ok || err != nil || time.Since(got) > time.Minute {
		t.Errorf("stored acceptance time = %q (ok %v); want the time of the latest acceptance", at, ok)
	}
}

// Review of 2026-12-31. The cloud must be able to tell an old acceptance that
// is sent again from a new one: the till says when it was given, and which
// agreement was shown. An acceptance stored by an earlier build carries no
// agreement version, and the till never invents one.
func TestTheAcceptanceIsSentWithItsTimeAndTheAgreementShown(t *testing.T) {
	ctx := context.Background()
	for name, old := range map[string]bool{"new": false, "stored by an earlier build": true} {
		resetState()
		srv, rec := newTermsEndpoint(t, http.StatusOK)
		kv := newFakeKV()
		if err := RecordTermsAcceptance(ctx, kv, "de"); err != nil {
			t.Fatal(err)
		}
		at := kv.get("marketplace.terms_accepted_at")
		if old {
			at = "2026-11-20T09:00:00Z"
			_ = kv.Set(ctx, "marketplace.terms_accepted_at", at)
			_ = kv.Set(ctx, "marketplace.terms_dpa_version", "")
		}
		if err := SendTermsAcceptance(ctx, termsCfg(srv.URL), kv); err != nil {
			t.Fatal(err)
		}
		dpa, has := rec.body["dpa_version"]
		if rec.body["accepted_at"] != at || at == "" || has == old || (!old && dpa != "dpa-v1.2") {
			t.Errorf("%s: sent %v", name, rec.body)
		}
	}
}

// The agreement has a newer version than the one shown: the acceptance is
// forgotten, so that the box is offered again.
func TestAnAcceptanceOfAnOlderAgreementIsForgotten(t *testing.T) {
	resetState()
	ctx := context.Background()
	srv, _ := newTermsEndpoint(t, http.StatusConflict)
	kv := newFakeKV()
	_ = RecordTermsAcceptance(ctx, kv, "en")
	if err := SendTermsAcceptance(ctx, termsCfg(srv.URL), kv); err == nil {
		t.Fatal("no error")
	}
	if _, _, _, ok := AcceptedTerms(ctx, kv); ok {
		t.Error("the refused acceptance still stands")
	}
}

// The till joined another shop while the request was on its way: the answer
// is the old shop's and marks nothing for the new one.
func TestAnAnswerForTheShopTheTillLeftMarksNothing(t *testing.T) {
	resetState()
	ctx := context.Background()
	kv := newFakeKV()
	_ = RecordTermsAcceptance(ctx, kv, "en")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = kv.Set(ctx, keyStoreID, "store-other")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	_ = SendTermsAcceptance(ctx, termsCfg(srv.URL), kv)
	if TermsSent(ctx, kv) {
		t.Error("marked as sent for the shop the till is in now")
	}
}

// "Register as a new shop": what was accepted for the old shop is not the new
// shop's acceptance.
func TestANewShopIsRegisteredWithoutTheOldShopsAcceptance(t *testing.T) {
	resetState()
	t.Cleanup(resetState)
	ctx := context.Background()
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/stores/register") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"store_id":"store-new","merchant_id":"m","token":"tok2"}}`)
	}))
	defer srv.Close()
	kv := newFakeKV()
	cfg := registeredTill(t, srv.URL, kv)
	_ = RecordTermsAcceptance(ctx, kv, "en")
	_ = markTermsSent(ctx, kv, TermsVersion)
	_ = kv.Set(ctx, keyRegisterKeyRefused, "2026-02-01T09:00:00Z")
	_, _ = StartAsNewStore(ctx, cfg, kv)
	if kv.get(keyStoreID) != "store-new" {
		t.Fatalf("setup: store = %q", kv.get(keyStoreID))
	}
	for k := range got {
		if strings.HasPrefix(k, "terms_") || k == "dpa_version" || k == "accepted_at" {
			t.Errorf("the new shop was registered with %s = %v", k, got[k])
		}
	}
	if _, _, _, ok := AcceptedTerms(ctx, kv); ok || TermsSent(ctx, kv) {
		t.Error("the till says that the new shop accepted")
	}
}
