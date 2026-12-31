package pages

// The country on Settings > Shop details (owner request 2026-12-30). It is
// the shop's one country, store.country: tax, receipts, plugins and signing
// follow it. This file adds no rule of its own; it runs the invariant every
// other writer of that key runs (fiscal_country_change.go), and only for a
// choice the operator confirmed.

import (
	"context"
	"net/http"
	"strings"

	"github.com/universaltill/universal-till/internal/countries"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// keyCountryConfirm refuses a changed country the form did not confirm.
const keyCountryConfirm = "settings.shop_details.error.country_confirm"

// keyCountryUnknown refuses a posted country that is in no list.
const keyCountryUnknown = "address.country_unknown"

// shopCountryLocked: this session may not move the shop's country, because
// its signing device is confirmed and only the owner may leave that market.
func shopCountryLocked(r *http.Request, d *common.Deps) bool {
	return signingDeviceConfigured(r.Context(), d) && !canPerform(d, r, "fiscal_tse_override")
}

// shopCountryEdit is what one Shop details save does to the country.
type shopCountryEdit struct {
	From, To string // To is "" when the save leaves the country alone
	locale   string // the language the new country brings, "" for none
}

func (e shopCountryEdit) changes() bool { return e.To != "" }

// readShopCountryEdit reads the form's country against the stored one. A
// shop without a real country takes the one picked. A shop that has one
// changes it only when the operator picked another than the page showed
// (country_was) and confirmed exactly that one (country_confirmed); a page
// that shows an out-of-date country therefore never puts it back. errKey is
// set when the change is refused.
func readShopCountryEdit(r *http.Request, stored string) (e shopCountryEdit, errKey string) {
	field := func(k string) string { return strings.ToUpper(strings.TrimSpace(r.Form.Get(k))) }
	stored = strings.ToUpper(strings.TrimSpace(stored))
	e.From = stored
	picked, was := field("country"), field("country_was")
	switch {
	case picked == "" || picked == stored:
	case !countries.Known(picked):
		return e, keyCountryUnknown
	case !countries.Known(stored):
		e.To = picked
	case was == "" || picked == was:
	case field("country_confirmed") != picked:
		return e, keyCountryConfirm
	default:
		e.To = picked
	}
	return e, ""
}

// prepare runs what must happen before the new country (already in kv) is
// stored and adds the language that travels with it. On a joined till the main till does
// both when it applies the write (sync_settings.go).
func (e *shopCountryEdit) prepare(r *http.Request, d *common.Deps, kv map[string]string) error {
	if !e.changes() {
		return nil
	}
	if tillFollowsMain(r.Context(), d) {
		return nil
	}
	loc, err := derivedLocaleForCountry(r.Context(), d, e.To)
	if err != nil {
		logging.L().Warnf("shop details: derive locale for country: %v", err)
	} else if loc != "" {
		e.locale = loc
		kv[common.KeyLocale] = loc
	}
	return clearFiscalStateForCountryChange(r.Context(), d, actorIDFor(r), e.To)
}

// apply makes the stored country live: this till's state, language and
// engines, and on a main till the country's packs and the customers' phone
// numbers.
func (e *shopCountryEdit) apply(ctx context.Context, d *common.Deps) {
	if !e.changes() {
		return
	}
	follows := tillFollowsMain(ctx, d)
	if follows { // the main till's answer was mirrored into store.locale
		if v, _, _ := d.Settings.Get(ctx, common.KeyLocale); localeSafeToPreset(v) {
			e.locale = v
		}
	}
	st := d.UpdateState(func(s *common.RuntimeState) {
		s.Country = e.To
		if e.locale != "" {
			s.Locale = e.locale
		}
	})
	httpx.SetDefaultLocale(st.Locale)
	if !follows {
		queueBasePluginsForCountryChange(ctx, d, e.To)
		startCustomerPhoneE164BackfillForCountryChange(d)
	}
	applyEngineConfig(ctx, d)
}
