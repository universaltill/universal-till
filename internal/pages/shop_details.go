package pages

// Shop details (ADR-0238, ut-docs#7717 tier 1 city, ut-docs#7720 tier 2
// contact details): the wizard's parsing, the shared settings write, and
// the till-side sharing audit record. Raw SQL stays in internal/data: every
// read and write here goes through SettingsRepo / POSRepo.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/countries"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

// Wizard and Settings error keys.
const (
	keyCityRequired     = "setup.error.city_required"
	keyCityInvalid      = "setup.error.city_invalid"
	keyDetailsErrPrefix = "setup.details.error."
)

// auditShopDetailsSharing is the till-side record of a sharing decision
// (ADR-0238 d2): {sharing, notice_version, fields:[names]}, never values.
const auditShopDetailsSharing = "shop_details_sharing_changed"

// cityErrKey maps a config.NormalizePlaceName refusal to its message key.
func cityErrKey(err error) string {
	if errors.Is(err, config.ErrStoreNameRequired) {
		return keyCityRequired
	}
	return keyCityInvalid
}

// setupCity checks the wizard's town or city. optional: a cloud-paired shop
// whose country step was skipped may leave it blank (nothing saved).
func setupCity(raw string, optional bool) (string, string) {
	if optional && strings.TrimSpace(raw) == "" {
		return "", ""
	}
	city, err := config.NormalizePlaceName(raw)
	if err != nil {
		return "", cityErrKey(err)
	}
	return city, ""
}

// cloudSkipsCountry mirrors the wizard's skip(2): the held pairing brought a
// country the wizard knows.
func cloudSkipsCountry(r *http.Request, d *common.Deps, h *heldCloudPairing) bool {
	countries, err := wizardCountries(r.Context(), d.Db)
	if err != nil {
		countries = builtinSetupCountries()
	}
	return cloudShopView(r, h, countries).HasCountry
}

// setupDetailsFromForm reads the details step's fields (details_<field>).
func setupDetailsFromForm(r *http.Request) shopdetails.Details {
	var det shopdetails.Details
	for _, f := range shopdetails.Fields {
		det.Set(f, r.PostFormValue("details_"+f))
	}
	return det
}

// detailsView is the template's field -> value map.
func detailsView(det shopdetails.Details) map[string]string {
	out := make(map[string]string, len(shopdetails.Fields))
	for _, f := range shopdetails.Fields {
		out[f] = det.Get(f)
	}
	return out
}

// detailsErrKey maps a shopdetails.Normalize refusal to its message key.
func detailsErrKey(err error) string {
	switch {
	case errors.Is(err, shopdetails.ErrTooLong):
		return keyDetailsErrPrefix + "too_long"
	case errors.Is(err, shopdetails.ErrPhone):
		return keyDetailsErrPrefix + "phone"
	case errors.Is(err, shopdetails.ErrEmail):
		return keyDetailsErrPrefix + "email"
	case errors.Is(err, shopdetails.ErrWebsite):
		return keyDetailsErrPrefix + "website"
	}
	return keyDetailsErrPrefix + "characters"
}

// setupDetails parses the wizard's details step. It records a decision
// (sharing "on" or "off") only when the step was shown, not skipped
// (share_details_shown=1 rides inside the step's fieldset, which Skip
// disables) and at least one field is filled; otherwise sharing is "" and
// nothing is saved (UX §2: a skip is neither an opt-out nor an opt-in).
func setupDetails(r *http.Request) (shopdetails.Details, string, string) {
	if r.PostFormValue("share_details_shown") != "1" {
		return shopdetails.Details{}, "", ""
	}
	det, _, err := shopdetails.Normalize(setupDetailsFromForm(r))
	if err != nil {
		return shopdetails.Details{}, "", detailsErrKey(err)
	}
	if det.Empty() {
		return shopdetails.Details{}, "", ""
	}
	sharing := shopdetails.SharingOff
	if r.PostFormValue("share_details") == shopdetails.SharingOn {
		sharing = shopdetails.SharingOn
	}
	return det, sharing, ""
}

// shopDetailsSettings is the settings write for a sharing decision made
// with det on screen: every field (blank clears it), the state, the notice
// version shown beside the tick, and the local time.
func shopDetailsSettings(det shopdetails.Details, sharing string, now time.Time) map[string]string {
	kv := make(map[string]string, len(shopdetails.Fields)+6)
	for _, f := range shopdetails.Fields {
		kv[shopdetails.SettingKey(f)] = det.Get(f)
	}
	kv[shopdetails.KeySharing] = sharing
	kv[shopdetails.KeyNoticeVersion] = shopdetails.NoticeVersion
	kv[shopdetails.KeyChangedAt] = now.UTC().Format(time.RFC3339)
	clearCloudAnswer(kv)
	return kv
}

// shopDetailsAuditPayload: names only, never values.
func shopDetailsAuditPayload(det shopdetails.Details, sharing string) map[string]any {
	return map[string]any{
		"sharing":        sharing,
		"notice_version": shopdetails.NoticeVersion,
		"fields":         det.Filled(),
	}
}

// detailFieldSpec is one tier-2 input as the wizard and the Settings card
// render it (UX §2 "Fields"): no native required, phone/email/website LTR.
type detailFieldSpec struct {
	Name, Type, LabelKey, Dir, Autocomplete, Autocap, Inputmode, EnterKey string
	Max                                                                   int
	NoSpellcheck                                                          bool
	// Optional fields are not required to save; Extra ones (address lines 3
	// and 4) sit behind an "Add another line" link unless they hold a value.
	Optional, Extra bool
}

// detailFieldSpecs lists the fields in shopdetails.Fields order.
func detailFieldSpecs() []detailFieldSpec {
	return []detailFieldSpec{
		{Name: "company", Type: "text", LabelKey: "address.company", Dir: "auto", Autocomplete: "organization", Autocap: "words", EnterKey: "next", Max: shopdetails.MaxAddressRunes, Optional: true},
		{Name: "line1", Type: "text", LabelKey: "address.line1", Dir: "auto", Autocomplete: "address-line1", Autocap: "words", EnterKey: "next", Max: shopdetails.MaxAddressRunes},
		{Name: "line2", Type: "text", LabelKey: "address.line2", Dir: "auto", Autocomplete: "address-line2", Autocap: "words", EnterKey: "next", Max: shopdetails.MaxAddressRunes, Optional: true},
		{Name: "line3", Type: "text", LabelKey: "address.line3", Dir: "auto", Autocomplete: "address-line3", Autocap: "words", EnterKey: "next", Max: shopdetails.MaxAddressRunes, Optional: true, Extra: true},
		{Name: "line4", Type: "text", LabelKey: "address.line4", Dir: "auto", Autocomplete: "off", Autocap: "words", EnterKey: "next", Max: shopdetails.MaxAddressRunes, Optional: true, Extra: true},
		{Name: "region", Type: "text", LabelKey: "address.region", Dir: "auto", Autocomplete: "address-level1", Autocap: "words", EnterKey: "next", Max: shopdetails.MaxAddressRunes, Optional: true},
		{Name: "postcode", Type: "text", LabelKey: "setup.details.postcode", Dir: "auto", Autocomplete: "postal-code", Autocap: "characters", EnterKey: "next", Max: shopdetails.MaxAddressRunes, NoSpellcheck: true},
		{Name: "contact_name", Type: "text", LabelKey: "setup.details.contact_name", Dir: "auto", Autocomplete: "name", Autocap: "words", EnterKey: "next", Max: shopdetails.MaxContactNameRunes, NoSpellcheck: true},
		{Name: "phone", Type: "tel", LabelKey: "setup.details.phone", Dir: "ltr", Autocomplete: "tel", Inputmode: "tel", EnterKey: "next", Max: shopdetails.MaxPhoneLen},
		{Name: "email", Type: "email", LabelKey: "setup.details.email", Dir: "ltr", Autocomplete: "email", Autocap: "none", Inputmode: "email", EnterKey: "next", Max: shopdetails.MaxEmailLen, NoSpellcheck: true},
		{Name: "website", Type: "url", LabelKey: "setup.details.website", Dir: "ltr", Autocomplete: "url", Autocap: "none", Inputmode: "url", EnterKey: "done", Max: shopdetails.MaxWebsiteLen, NoSpellcheck: true},
	}
}

// shopDetailsCardView is the Settings "Shop details" card's data (UX §5).
func shopDetailsCardView(r *http.Request, d *common.Deps, all map[string]string) map[string]any {
	get := func(k string) string { return strings.TrimSpace(all[k]) }
	det := shopdetails.Load(get)
	sharing := get(shopdetails.KeySharing)
	v := map[string]any{
		"city":          get(shopdetails.KeyCity),
		"details":       detailsView(det),
		"fields":        detailFieldSpecs(),
		"contactFields": pickSpecs("contact_name", "phone", "email", "website"),
		// ADR-0238 d2: ticked unless the shop chose "off"; never-decided
		// shows ticked, as in the wizard.
		"share": sharing != shopdetails.SharingOff,
		// A paid plan needs the business details and shares them: the card
		// shows a statement instead of the tick (the save forces it).
		"paid":    shopOnPaidPlan(r, d),
		"stopped": get(enroll.KeyStopped) == "true",
	}
	// Cloud copy (the shop's profile on my.): fill what is empty here, list
	// what differs; never overwrite (shopdetails.Reconcile).
	tillVals := map[string]string{"city": get(shopdetails.KeyCity)}
	for _, f := range shopdetails.Fields {
		tillVals[f] = det.Get(f)
	}
	changed, _ := time.Parse(time.RFC3339, get(shopdetails.KeyChangedAt))
	rec := shopdetails.Reconcile(tillVals, shopdetails.ParseCloudCopy(get(shopdetails.KeyCloudProfile)), changed)
	if len(rec.Prefill) > 0 {
		dv := v["details"].(map[string]string)
		for f, val := range rec.Prefill {
			if f == "city" {
				v["city"] = val
			} else {
				dv[f] = val
			}
		}
		v["prefilled"] = len(rec.Prefill)
	}
	if len(rec.Conflicts) > 0 {
		v["conflicts"] = rec.Conflicts
	}
	// The address as the shared address form reads it (after the cloud prefill).
	addr := map[string]string{"city": v["city"].(string)}
	for f, val := range v["details"].(map[string]string) {
		addr[f] = val
	}
	v["addrValues"] = addr
	// The country sits in the address form, as on a customer address. The
	// blank and the "Other" catch-all are no country yet: the picker starts
	// empty and asks for no confirmation.
	code := strings.ToUpper(get(common.KeyCountry))
	v["countryCode"] = ""
	if countries.Known(code) {
		v["countryCode"] = code
		v["countryLocked"] = shopCountryLocked(r, d)
	}
	v["missing"] = shopdetails.Missing(code, get(shopdetails.KeyCity), det)
	// ut-docs#7722: the "Use my current location" button exists only for a
	// registered till that is not stopped; the page script hides it further
	// where the browser cannot or the network is down.
	v["locate"] = tillCanLocate(d, v["stopped"] == true)
	switch {
	case sharing == shopdetails.SharingOff && get(shopdetails.KeyWithdrawPending) == "true":
		v["status"] = "settings.shop_details.status_withdrawing"
	case sharing == shopdetails.SharingOn && !det.Empty():
		status, at := shopDetailsCloudStatus(shopdetails.PaidDefaultSharing(get, shopOnPaidPlan(r, d)))
		v["status"] = status
		if at != "" {
			v["statusAt"] = at
		}
	default:
		v["status"] = "settings.shop_details.status_off"
	}
	return v
}

// shopDetailsCloudStatus words a sharing-on card from the cloud's last
// answer (ut-docs#7738). The answer counts only while it is bound to the
// block the till would send now (digest of shopdetails.Report, the same
// function the check-in uses); otherwise, or when the answer is missing or
// needs a date it lacks, the line is "pending". The returned time (RFC 3339)
// is non-empty exactly for the statuses whose English takes one %s.
func shopDetailsCloudStatus(get func(string) string) (status, at string) {
	const p = "settings.shop_details."
	block, _ := shopdetails.Report(get)
	if block == nil || shopdetails.Digest(block) != get(shopdetails.KeyCloudReport) {
		return p + "status_pending", ""
	}
	dated := func(key string) (string, string) {
		t, err := time.Parse(time.RFC3339, get(shopdetails.KeyCloudAt))
		if err != nil {
			return p + "status_pending", ""
		}
		return key, t.UTC().Format(time.RFC3339)
	}
	switch get(shopdetails.KeyCloudState) {
	case shopdetails.CloudStored:
		return dated(p + "status_shared")
	case shopdetails.CloudHeldOlder:
		return dated(p + "status_held_older")
	case shopdetails.CloudUnconfirmed:
		return dated(p + "status_sent")
	case shopdetails.CloudNotCollected:
		return p + "status_not_collected", ""
	}
	return p + "status_pending", ""
}

// clearCloudAnswer adds the "no answer yet" marks to kv: a new sharing
// decision or edit starts a fresh question, so an older answer must not be
// reused when the same values come round again (ut-docs#7738).
func clearCloudAnswer(kv map[string]string) {
	kv[shopdetails.KeyCloudState] = ""
	kv[shopdetails.KeyCloudAt] = ""
	kv[shopdetails.KeyCloudReport] = ""
}

// registerShopDetails wires the Settings card's save, the reminder banner
// poll and its dismissal (ut-docs#7720, ut-docs#7717).
func registerShopDetails(mux *http.ServeMux, d *common.Deps) {
	posRepo := data.NewPOSRepo(d.Db)
	registerShopDetailsLocate(mux, d) // ut-docs#7722
	registerShopDetailsLookup(mux, d)

	mux.HandleFunc("POST /api/settings/shop-details", func(w http.ResponseWriter, r *http.Request) {
		// Validate BEFORE the elevation gate (ut-docs#557 convention).
		_ = r.ParseForm()
		locale := httpx.RequestLocale(r)
		refuseWith := func(status int, key string) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(status)
			fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(httpx.T(locale, key)))
		}
		refuse := func(key string) { refuseWith(http.StatusBadRequest, key) }
		city, err := config.NormalizePlaceName(r.Form.Get("city"))
		if err != nil {
			refuse(cityErrKey(err))
			return
		}
		det, _, err := shopdetails.Normalize(setupDetailsFromForm(r))
		if err != nil {
			refuse(detailsErrKey(err))
			return
		}
		share := r.Form.Get("share_details") == shopdetails.SharingOn
		// A paid plan shares its business details and they are required: set
		// here from the till's own plan state, whatever the form says.
		paid := shopOnPaidPlan(r, d)
		if paid {
			share = true
		}
		// The Settings form posts strict=1: its Save needs every required
		// field (the website stays optional). Only this form's Save asks;
		// selling never depends on these details.
		stored, _, err := d.Settings.Get(r.Context(), common.KeyCountry)
		if err != nil {
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		country, errKey := readShopCountryEdit(r, stored)
		if errKey != "" {
			refuse(errKey)
			return
		}
		// A local-plan form with every address and contact field empty is the
		// old way to erase them from this till ("empty the fields and save"):
		// it stays allowed. Anything else, and every paid-plan save, needs
		// every required field.
		erasing := !paid && det.Empty()
		if (r.Form.Get("strict") == "1" || paid) && !erasing {
			code := country.From
			if country.changes() {
				code = country.To
			}
			if !countries.Known(code) || len(shopdetails.Missing(code, city, det)) > 0 {
				refuse("settings.shop_details.error.required")
				return
			}
		}
		// Refused before a PIN is asked for: an approver's PIN never grants
		// the owner's authority over a confirmed signing device.
		if country.changes() && countryChanging(d, country.To) && shopCountryLocked(r, d) {
			refuseWith(http.StatusForbidden, "fiscaldevice.error.owner_required_country_change")
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			hidden := []elevationHiddenField{{Name: "city", Value: city}, {Name: "share_details_shown", Value: "1"}, {Name: "strict", Value: r.Form.Get("strict")}, {Name: "country", Value: r.Form.Get("country")},
				{Name: "country_was", Value: r.Form.Get("country_was")}, {Name: "country_confirmed", Value: r.Form.Get("country_confirmed")}}
			for _, f := range shopdetails.Fields {
				hidden = append(hidden, elevationHiddenField{Name: "details_" + f, Value: det.Get(f)})
			}
			if share {
				hidden = append(hidden, elevationHiddenField{Name: "share_details", Value: shopdetails.SharingOn})
			}
			renderElevationPrompt(w, r, "/api/settings/shop-details", "#shop-details-msg",
				httpx.T(locale, "elevation.summary.shop_details"), hidden, elev)
			return
		}
		ctx := r.Context()
		get := func(k string) string { v, _, _ := d.Settings.Get(ctx, k); return strings.TrimSpace(v) }
		prev := shopdetails.Load(get)
		prevSharing := get(shopdetails.KeySharing)
		prevCity := get(shopdetails.KeyCity)

		// The decision this save records (UX §5): filled fields follow the
		// tick; emptying a shared set is a withdrawal; emptying a never-shared
		// one leaves the decision as it was.
		sharing := prevSharing
		switch {
		case !det.Empty() && share:
			sharing = shopdetails.SharingOn
		case !det.Empty():
			sharing = shopdetails.SharingOff
		case prevSharing == shopdetails.SharingOn:
			sharing = shopdetails.SharingOff
		}
		kv := map[string]string{shopdetails.KeyCity: city}
		changedFields := []string{}
		for _, f := range shopdetails.Fields {
			kv[shopdetails.SettingKey(f)] = det.Get(f)
			if det.Get(f) != prev.Get(f) {
				changedFields = append(changedFields, f)
			}
		}
		if country.changes() {
			kv[common.KeyCountry] = country.To
			changedFields = append(changedFields, "country")
		}
		sharingChanged := sharing != prevSharing
		if sharingChanged || (sharing == shopdetails.SharingOn && len(changedFields) > 0) {
			kv[shopdetails.KeySharing] = sharing
			kv[shopdetails.KeyNoticeVersion] = shopdetails.NoticeVersion
			kv[shopdetails.KeyChangedAt] = time.Now().UTC().Format(time.RFC3339)
			clearCloudAnswer(kv)
		}
		withdraw := prevSharing == shopdetails.SharingOn && sharing == shopdetails.SharingOff
		if withdraw {
			kv[shopdetails.KeyWithdrawPending] = "true"
		} else if sharing == shopdetails.SharingOn {
			kv[shopdetails.KeyWithdrawPending] = ""
		}
		if err := country.prepare(r, d, kv); err != nil {
			logging.L().Errorf("settings: shop details: prepare the country change: %v", err)
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		if err := saveShopSettings(ctx, d, elev, kv); err != nil {
			if !respondSettingsSyncError(w, r, err) {
				http.Error(w, "could not save", http.StatusInternalServerError)
			}
			return
		}
		country.apply(ctx, d)
		// The card shows checkin-notice-v3 beside the fields (legal #7716 H3).
		if err := enroll.MarkNoticeShown(ctx, d.Settings, time.Now()); err != nil {
			logging.L().Warnf("settings: remember that the registration notice was shown: %v", err)
		}
		if sharingChanged {
			settingsAudit(r, posRepo, elev, "settings", shopdetails.KeySharing, auditShopDetailsSharing,
				shopDetailsAuditPayload(det, sharing))
		}
		if len(changedFields) > 0 || city != prevCity {
			names := append([]string(nil), changedFields...)
			if city != prevCity {
				names = append(names, "city")
			}
			settingsAudit(r, posRepo, elev, "settings", "shop.details", "shop_details_changed",
				map[string]any{"fields": names})
		}
		if country.changes() {
			settingsAudit(r, posRepo, elev, "settings", common.KeyCountry, "setting_upserted",
				map[string]any{"key": common.KeyCountry, "from": country.From, "value": country.To})
			// The whole page follows the country and its language.
			w.Header().Set("HX-Refresh", "true")
		}
		// Shared values, a withdrawal and a new city or country go out now, not at the
		// next start (ADR-0238 d2; an operator check-in is allowed on an
		// unpaid or stopped till, ADR-0148).
		if withdraw || city != prevCity || country.changes() || (sharing == shopdetails.SharingOn && (sharingChanged || len(changedFields) > 0)) {
			requestOperatorCheckin(d, operatorCheckinWindow)
		}
		settingsRespondSaved(w, r, elev)
	})

	mux.HandleFunc("GET /ui/shop-details-notice", func(w http.ResponseWriter, r *http.Request) {
		if !shopDetailsReminderDue(r, d) {
			w.WriteHeader(http.StatusOK)
			return
		}
		httpx.RenderPartial("ui/partials/shop_details_notice.html", map[string]any{})(w, r)
	})

	mux.HandleFunc("POST /api/settings/shop-details/dismiss-reminder", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		// Shop-wide, so a joined till's dismissal reaches the main till too.
		elev := settingsChangeCheck(d, r, "settings", "")
		if err := saveShopSettings(r.Context(), d, elev, map[string]string{shopdetails.KeyReminderDismissedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
			logging.L().Warnf("shop-details reminder: dismissal not stored: %v", err)
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// keySetupCompletedAt (RFC 3339) is when the wizard finished; the reminder
// waits 24 hours after it. A till set up before it existed has none and
// counts as set up long ago.
const keySetupCompletedAt = "setup.completed_at"

// shopDetailsReminderDue is the one reminder banner's rule (UX §4): a
// manager, not on the sale screen, /name-shop or /settings; every tier-2
// field empty; the shop has not chosen "off"; never dismissed; "Send usage
// facts" on; setup finished over 24 hours ago; no tier-1 nudge active (the
// shop-name banner or the name gate wins: at most one banner); and never on
// a public demo till.
func shopDetailsReminderDue(r *http.Request, d *common.Deps) bool {
	if onSaleScreen(r) || onNameShopPage(r) || onPagePath(r, "/settings") || !canPerform(d, r, "settings") || noticeReadBannerDue(r, d) {
		return false
	}
	// A public demo till (ADR-0113) never reports and refuses the card's
	// save and this banner's dismissal: it never asks.
	if d.Cfg != nil && d.Cfg.Demo {
		return false
	}
	ctx := r.Context()
	all := map[string]string{}
	for _, k := range append([]string{common.KeyStoreName, shopdetails.KeySharing, shopdetails.KeyReminderDismissedAt,
		enroll.KeyStopped, keySetupCompletedAt}, settingKeys()...) {
		v, _, err := d.Settings.Get(ctx, k)
		if err != nil {
			return false
		}
		all[k] = strings.TrimSpace(v)
	}
	if all[shopdetails.KeySharing] == shopdetails.SharingOff || all[shopdetails.KeyReminderDismissedAt] != "" || all[enroll.KeyStopped] == "true" {
		return false
	}
	if !shopdetails.Load(func(k string) string { return all[k] }).Empty() {
		return false
	}
	if t, err := time.Parse(time.RFC3339, all[keySetupCompletedAt]); err == nil && time.Since(t) < 24*time.Hour {
		return false
	}
	if config.IsPlaceholderStoreName(all[common.KeyStoreName]) {
		return false
	}
	if shop, till, city, err := missingShopNames(ctx, d); err != nil || shop || till || city {
		return false
	}
	return true
}

func settingKeys() []string {
	out := make([]string, 0, len(shopdetails.Fields))
	for _, f := range shopdetails.Fields {
		out = append(out, shopdetails.SettingKey(f))
	}
	return out
}

// onPagePath is onSaleScreen's twin for any page path.
func onPagePath(r *http.Request, path string) bool {
	for _, h := range []string{"HX-Current-URL", "Referer"} {
		v := r.Header.Get(h)
		if v == "" {
			continue
		}
		if u, err := url.Parse(v); err == nil {
			return u.Path == path
		}
	}
	return false
}

// countryDisplay is the shop's country as the read-only "Country:" line
// shows it: its translated name when the wizard knows it, else the code.
func countryDisplay(r *http.Request, d *common.Deps, code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" {
		return ""
	}
	wizardList, err := wizardCountries(r.Context(), d.Db)
	if err != nil {
		wizardList = builtinSetupCountries()
	}
	for _, c := range wizardList {
		if c.Code == code && c.NameKey != "" {
			return httpx.T(httpx.RequestLocale(r), c.NameKey)
		}
	}
	if k := countries.NameKey(code); k != "" {
		return httpx.T(httpx.RequestLocale(r), k)
	}
	return code
}

// pickSpecs returns the named field specs in the order given.
func pickSpecs(names ...string) []detailFieldSpec {
	all := detailFieldSpecs()
	out := make([]detailFieldSpec, 0, len(names))
	for _, n := range names {
		for _, f := range all {
			if f.Name == n {
				out = append(out, f)
			}
		}
	}
	return out
}

// shopOnPaidPlan: the shop's effective plan (the entitlement the till already
// caches from the cloud, ADR-0060) is a paid rung. An offline till, an
// unconfirmed, lapsed or unknown plan is the local plan, so nothing is ever
// locked by missing information.
func shopOnPaidPlan(r *http.Request, d *common.Deps) bool {
	return shopPaidNow(r.Context(), d)
}

// shopPaidNow is shopOnPaidPlan without a request (the check-in builder).
func shopPaidNow(ctx context.Context, d *common.Deps) bool {
	if d == nil || d.Settings == nil {
		return false
	}
	return entitlement.PlanAtLeast(entitlement.EffectivePlan(ctx, d.Settings, time.Now()), entitlement.PlanLocalPlus)
}

// cloudSaveShopDetails is the save_shop_details hook (ut-docs#7725): a my.
// edit of the shop details. Main or standalone till only; the details must be
// shared (sharing on, or a paid shop that has not objected); the request must
// not be older than the cloud copy the till last stored. Each requested field
// is applied only if the till has not changed it since it last saw the cloud
// copy (shopdetails.ApplyRequest); the rest is kept. The answer names fields,
// never values.
func cloudSaveShopDetails(ctx context.Context, d *common.Deps, baseRev int64, values map[string]string) (string, error) {
	fail := func(key, msg string) (string, error) {
		return "", &cloudsync.ReasonError{Key: key, Message: msg}
	}
	if d.SyncPrimaryURL(ctx) != "" {
		return fail("main_till_only", "shop details are changed on the main till")
	}
	get := func(k string) string { v, _, _ := d.Settings.Get(ctx, k); return v }
	if shopdetails.PaidDefaultSharing(get, shopPaidNow(ctx, d))(shopdetails.KeySharing) != shopdetails.SharingOn {
		return fail("details_not_shared", "the shop details are not shared with the cloud")
	}
	// A shop type chosen in my. re-syncs the whole template here (owner
	// 2026-12-13); every other field follows the normal rules below.
	wantType, hasType := values["shop_type"]
	if hasType {
		rest := make(map[string]string, len(values))
		for k, v := range values {
			if k != "shop_type" {
				rest[k] = v
			}
		}
		values = rest
	}
	kv, applied, kept, _, err := shopdetails.ApplyRequest(get, shopdetails.ParseCloudCopy(get(shopdetails.KeyCloudProfile)), baseRev, values)
	if err == nil && hasType {
		if changed, terr := applyShopTypeFromCloud(ctx, d, wantType); terr != nil {
			return fail("shop_type_failed", "the shop type could not be changed")
		} else if changed {
			applied = append(applied, "shop_type")
		} else {
			kept = append(kept, "shop_type")
		}
	}
	switch {
	case errors.Is(err, shopdetails.ErrStale):
		return fail(cloudsync.ReasonSettingStale, "the request was made from an older version")
	case err != nil:
		return fail("invalid_details", "a value is not valid")
	}
	if len(kv) > 0 {
		kv[shopdetails.KeyChangedAt] = time.Now().UTC().Format(time.RFC3339)
		// settings-write:allow cloud directive, main till only (refused above on an additional till)
		if err := d.Settings.SetMany(ctx, kv); err != nil {
			return "", err
		}
		auditCloudDirective(ctx, d, "settings", "shop_details", "shop_details_changed_via_cloud", map[string]any{"fields": applied})
	}
	res, _ := json.Marshal(map[string]any{"applied": nonNil(applied), "kept": nonNil(kept)})
	return string(res), nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
