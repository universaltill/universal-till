package enroll

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/config"
)

// TermsVersion is the cloud-service terms version this till build asks the
// operator to accept. It must be a version ut-cloud's internal/terms
// publishes, else the cloud answers 400 terms_version_unknown to
// POST /v1/stores/register (ut-docs#4717, ut-docs#4720).
//
// It is the identifier printed on the published Merchant Terms page
// (universaltill.com/<site>/legal/merchant-terms/, ut-docs#6449, legal
// B3/C8). A till that recorded the earlier "v0.1-draft" does not match, so
// AcceptedTerms reports false and the accept step is shown again.
const TermsVersion = "merchant-terms-v1.0"

// DPAVersion is the Data Processing Agreement version the accept box of this
// build names and links. When the cloud asks for an acceptance it names the
// version itself, and that one is shown and stored instead.
const DPAVersion = "dpa-v1.2"

// Per-till settings holding the operator's acceptance. They belong to the
// till that registers, so they are per-till (data.PerTillSettingPrefixes,
// db.TillCloudIdentityPrefixes) and never sync or join-copy to another till.
const (
	keyTermsVersion    = "marketplace.terms_version"
	keyTermsLocale     = "marketplace.terms_locale"
	keyTermsAcceptedAt = "marketplace.terms_accepted_at" // RFC3339 UTC
	// keyTermsDPAVersion is the agreement version shown with that acceptance;
	// empty for one stored by a build before 2026-12-31: nobody can say which
	// version was shown then, so the till does not either.
	keyTermsDPAVersion = "marketplace.terms_dpa_version"
	// keyTermsSentVersion is the terms version the cloud has confirmed for
	// this till (register() sent it, or POST /v1/stores/terms answered 200).
	// Same terms_ prefix, so it is per-till and never joins/syncs.
	keyTermsSentVersion = "marketplace.terms_sent_version"
)

// KeyTermsSignedName is the name typed by the person who accepted. It stays on
// this till: no request to the cloud carries it.
const KeyTermsSignedName = "marketplace.terms_signed_name"

// ErrTermsChanged: the cloud did not take the acceptance because the agreement
// has a newer version than the one shown. The stored acceptance is forgotten.
var ErrTermsChanged = errors.New("the agreement has a newer version than the one accepted")

// ErrNoTermsAcceptance: SendTermsAcceptance was called with no acceptance of
// the current TermsVersion recorded on this till.
var ErrNoTermsAcceptance = errors.New("no cloud-terms acceptance recorded on this till")

// TermsURL is where the operator reads the cloud terms in their language.
// Paths are region-tagged (ADR-0038); the page is the Merchant Terms
// (ut-docs#6449; the old cloud-terms addresses redirect to it). English is the operative text, so every locale other than
// German and Turkish links the English page.
func TermsURL(locale string) string { return termsURL(locale, "") }

// TermsURLChromeless is the same page in the website's chrome-less in-app
// view (/app/legal/, no Pricing or sign-up menu), used on play/appstore builds
// (ADR-0194 §3). Same document as TermsURL, so the consent matches the link.
func TermsURLChromeless(locale string) string { return termsURL(locale, "app/") }

// DPAURL is the Data Processing Agreement, accepted together with the
// Merchant Terms; chromeless as TermsURLChromeless.
func DPAURL(locale string, chromeless bool) string {
	app := ""
	if chromeless {
		app = "app/"
	}
	return strings.TrimSuffix(termsURL(locale, app), "merchant-terms/") + "dpa/"
}

func termsURL(locale, app string) string {
	site := "en-gb"
	switch termsLang(locale) {
	case "de":
		site = "de-de"
	case "tr":
		site = "tr-tr"
	}
	return "https://universaltill.com/" + site + "/" + app + "legal/merchant-terms/"
}

// termsLang is the lowercased primary language subtag ("de-AT" -> "de").
func termsLang(locale string) string {
	l := strings.ToLower(strings.TrimSpace(locale))
	if i := strings.IndexAny(l, "-_"); i >= 0 {
		l = l[:i]
	}
	return l
}

// RecordTermsAcceptance stores that the operator accepted the current
// TermsVersion now, in the given UI locale (kept as its language subtag).
// Callers invoke it only after an explicit tick on an operator-initiated
// registration; nothing here ever records an acceptance on its own.
func RecordTermsAcceptance(ctx context.Context, kv Settings, locale string) error {
	return RecordTermsAcceptanceOf(ctx, kv, locale, DPAVersion)
}

// RecordTermsAcceptanceOf is RecordTermsAcceptance for a page that showed the
// agreement version dpa.
func RecordTermsAcceptanceOf(ctx context.Context, kv Settings, locale, dpa string) error {
	for _, e := range [][2]string{
		{keyTermsDPAVersion, dpa},
		{keyTermsVersion, TermsVersion},
		{keyTermsLocale, termsLang(locale)},
		{keyTermsAcceptedAt, time.Now().UTC().Format(time.RFC3339)},
		{keyTermsSentVersion, ""}, // a new acceptance the cloud has not seen
	} {
		if err := kv.Set(ctx, e[0], e[1]); err != nil {
			return err
		}
	}
	return nil
}

// ClearTermsAcceptance forgets the stored acceptance and its sent marker: the
// till joined another shop, or the cloud did not take it because the
// agreement has a newer version. The person is asked again.
func ClearTermsAcceptance(ctx context.Context, kv Settings) error {
	for _, k := range []string{keyTermsVersion, keyTermsLocale, keyTermsAcceptedAt, keyTermsDPAVersion, keyTermsSentVersion, KeyTermsSignedName} {
		if err := kv.Set(ctx, k, ""); err != nil {
			return err
		}
	}
	return nil
}

// MarkTermsSent stores that the cloud confirmed the acceptance of the current
// TermsVersion (sent by internal/cloudsync from the till's accept page).
func MarkTermsSent(ctx context.Context, kv Settings) error {
	return markTermsSent(ctx, kv, TermsVersion)
}

// AcceptedTerms returns the stored acceptance; ok is true only when it is of
// the current TermsVersion (an older acceptance does not cover a new text).
// register() sends the acceptance only when ok. The plugin store's Download
// and install-from-marketplace ask first (ut-docs#4791); the other lazy
// triggers (wizard base plugins, cloud-directed installs, update, TSE) never
// ask: they send an acceptance only if one is already recorded.
func AcceptedTerms(ctx context.Context, kv Settings) (version, locale, acceptedAt string, ok bool) {
	version, _, _ = kv.Get(ctx, keyTermsVersion)
	if version != TermsVersion {
		return "", "", "", false
	}
	locale, _, _ = kv.Get(ctx, keyTermsLocale)
	acceptedAt, _, _ = kv.Get(ctx, keyTermsAcceptedAt)
	return version, locale, acceptedAt, true
}

// termsFields are the fields of an acceptance in a request to the cloud: what
// was accepted, when by this till's clock, and the agreement shown, if known.
// Empty when nothing current is stored.
func termsFields(ctx context.Context, kv Settings) map[string]string {
	version, locale, at, ok := AcceptedTerms(ctx, kv)
	if !ok {
		return nil
	}
	dpa, _, _ := kv.Get(ctx, keyTermsDPAVersion)
	out := map[string]string{"terms_version": version}
	for k, v := range map[string]string{"terms_locale": locale, "accepted_at": at, "dpa_version": dpa} {
		if v != "" {
			out[k] = v
		}
	}
	return out
}

// InShop reports whether this till is still in the shop storeID: an answer
// that arrives after a move belongs to the shop the till left. A till whose
// identity is not in the settings (set in the environment) never moves.
func InShop(ctx context.Context, kv Settings, storeID string) bool {
	now, _, err := kv.Get(ctx, keyStoreID)
	now = strings.TrimSpace(now)
	return err == nil && (now == "" || now == strings.TrimSpace(storeID))
}

// TermsSent reports whether the cloud has been told about this till's
// acceptance of the current TermsVersion.
func TermsSent(ctx context.Context, kv Settings) bool {
	v, _, _ := kv.Get(ctx, keyTermsSentVersion)
	return v == TermsVersion
}

// markTermsSent stores that the cloud has the acceptance of version v.
func markTermsSent(ctx context.Context, kv Settings, v string) error {
	return kv.Set(ctx, keyTermsSentVersion, v)
}

// SendTermsAcceptance sends the stored acceptance of an already registered
// till to the cloud (POST /v1/stores/terms, store-token Bearer;
// ut-docs#4792): a till registered before the terms step, or through a
// plugin install, never sent one. On 200 it records the sent marker. An
// error leaves the local acceptance intact so the operator can retry; the
// caller logs the raw error and shows a translated message.
func SendTermsAcceptance(ctx context.Context, cfg *config.Config, kv Settings) error {
	m := Effective(cfg).Marketplace
	storeID, token := currentStoreAuth(m)
	if m.EndpointURL == "" || storeID == "" || token == "" {
		return ErrTillNotRegistered
	}
	fields := termsFields(ctx, kv)
	if fields == nil {
		return ErrNoTermsAcceptance
	}
	version := fields["terms_version"]
	fields["store_id"], fields["app_version"] = storeID, buildinfo.Version
	payload, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	url := strings.TrimRight(m.EndpointURL, "/") + "/v1/stores/terms"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if !InShop(ctx, kv, storeID) {
		return ErrTillNotRegistered
	}
	if resp.StatusCode == http.StatusConflict {
		if err := ClearTermsAcceptance(ctx, kv); err != nil {
			return err
		}
		return ErrTermsChanged
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return newCloudHTTPError("terms", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return markTermsSent(ctx, kv, version)
}
