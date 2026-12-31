package pages

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/countries"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/shopdetails"
	"github.com/universaltill/universal-till/internal/taxrate"
	"github.com/universaltill/universal-till/internal/termsnotice"
)

// registrationAfterSetup is POST /api/setup's ADR-0200 (ut-docs#6559) hook.
// The wizard's last screen shows the "what this till tells us" notice and
// this request is its Finish button, so the notice has been shown: remember
// when (before anything is sent), then wake the background registration loop
// (enroll.autoRegisterLoop). It never calls the cloud itself, so the wizard
// finishes with no network and no delay; the loop registers in the
// background, retrying with capped backoff until it succeeds. A failure to
// store the notice is logged and swallowed: the loop then simply keeps
// waiting, and nothing is sent.
func registrationAfterSetup(ctx context.Context, d *common.Deps) {
	if err := enroll.MarkNoticeShown(ctx, d.Settings, time.Now()); err != nil {
		logging.L().Errorf("setup wizard: remember that the registration notice was shown: %v", err)
		return
	}
	enroll.KickAutoRegister()
}

// setupCountry prefills currency + tax for the wizard's country step (docs
// repo: architecture/zero-touch-setup.md, phase B). Compact by design —
// "Other" keeps the defaults and everything stays editable in Settings.
type setupCountry struct {
	Code         string
	NameKey      string
	Currency     string
	TaxRateBP    int
	TaxRate      string // TaxRateBP as a percent string ("8.1"), the form's value
	TaxInclusive bool
}

// setupShopTypes is the ADR-0026 shop-type taxonomy (café, retail, service
// trade, hospitality, market stall/pop-up, other) — reused verbatim, not a
// new list (ut-docs#539). Labels are the setup.shop_type.* locale keys. The
// list lives in internal/plugins so the manifest's `layout.shop_type:<type>`
// capability validates against the same set (ADR-0129, ut-docs#3176).
var setupShopTypes = plugins.ShopTypes()

func isValidShopType(v string) bool { return plugins.IsKnownShopType(v) }

// saveSetupShopType persists the wizard's shop type and runs what it drives
// (ut-docs#539, taxonomy per ADR-0026): optional, only a known value is
// saved - a garbage/absent value leaves the key unset, nothing else depends
// on it being present. The one save for a picked type and a cloud-supplied
// one (ADR-0171 §4). An error means the setting could not be written.
func saveSetupShopType(ctx context.Context, d *common.Deps, raw string) error {
	v := strings.TrimSpace(raw)
	if v == "" || !isValidShopType(v) {
		return nil
	}
	if err := d.Settings.Set(ctx, common.KeyShopType, v); err != nil {
		return err
	}
	// ADR-0190: the type's template drives the menu/settings layout (a
	// service shop's old salon layout included): rebuild it for the new type.
	// ADR-0190: the type's template seeds its few apply-once defaults
	// (replaces the retail/service order-type-off special case, ut-docs#3632).
	applyShopTemplate(ctx, d, v)
	d.ReloadTemplate(ctx)
	return nil
}

// wizardCountries reads the wizard's country list from country_settings
// (ut-docs#660) — the compile-time setupCountries slice that used to live
// here was moved into that table by ut-docs#659, and this is the read side
// finally catching up, so an admin's edits (or an operator-added country) in
// Settings → Country settings actually reach the one flow that most needs
// them (first-boot setup).
//
// TaxRateBP (basis points) is carried exactly and rendered with
// taxrate.FormatPercent ("20", "8.1") into the country step's prefill; the
// POST handler reads tax_rate_pct back with taxrate.ParsePercent into
// common.RuntimeState.TaxRateBP. Until ut-docs#3259 the till's default rate
// was whole-percent only, so a fractional country rate (Switzerland 8.1 %)
// was rounded here and silently lost.
//
// "OTHER" is always placed last, matching the original hardcoded slice's
// order and the UX convention of a "not listed" catch-all coming last in a
// dropdown — everything else keeps country_settings.List()'s own order
// (alphabetical by code), a deliberate, minor change from the original
// slice's hand-curated order; nothing in the wizard depends on that order
// beyond display sequence.
func wizardCountries(ctx context.Context, db *sql.DB) ([]setupCountry, error) {
	rows, err := data.NewCountrySettingsRepo(db).List(ctx)
	if err != nil {
		return nil, err
	}
	return countrySettingsToSetupCountries(rows), nil
}

// builtinSetupCountries is renderWizard's fallback when country_settings
// can't be read (review finding N2) — the exact values setupCountries used
// to hardcode before ut-docs#660, so a DB read failure degrades to the
// pre-#660 behaviour rather than taking down first boot entirely.
func builtinSetupCountries() []setupCountry {
	return countrySettingsToSetupCountries(data.BuiltinCountryDefaults())
}

// countrySettingsToSetupCountries is the one place CountrySetting (basis
// points, DB row) becomes setupCountry (the wizard's view model, carrying
// the same basis points plus their percent rendering) — shared by the live
// DB read and the builtin-defaults fallback so they can't drift from each
// other on rounding or OTHER-ordering.
func countrySettingsToSetupCountries(rows []data.CountrySetting) []setupCountry {
	out := make([]setupCountry, 0, len(rows))
	var other *setupCountry
	for _, r := range rows {
		sc := setupCountry{
			Code:         r.Code,
			NameKey:      r.NameKey,
			Currency:     r.Currency,
			TaxRateBP:    int(r.TaxRateBP),
			TaxRate:      taxrate.FormatPercent(int(r.TaxRateBP)), // exact, no rounding (ut-docs#3259)
			TaxInclusive: r.TaxInclusive,
		}
		if sc.Code == "OTHER" {
			other = &sc
			continue
		}
		out = append(out, sc)
	}
	// Every other country of the one ISO list is pickable too, with the
	// "Other" defaults (no currency, no rate: the shop sets them next). A
	// country_settings row, when there is one, wins.
	have := make(map[string]bool, len(out))
	for _, c := range out {
		have[c.Code] = true
	}
	for _, code := range countries.Codes {
		if !have[code] {
			out = append(out, setupCountry{Code: code, NameKey: countries.NameKey(code), TaxRate: taxrate.FormatPercent(0), TaxInclusive: true})
		}
	}
	if other != nil {
		out = append(out, *other)
	}
	return out
}

// sortSetupCountries orders the picker by each country's name in the
// request's language (that language's collation), "Other" last.
func sortSetupCountries(r *http.Request, list []setupCountry) []setupCountry {
	locale := httpx.RequestLocale(r)
	name := func(c setupCountry) string {
		if c.NameKey == "" {
			return c.Code
		}
		return httpx.T(locale, c.NameKey)
	}
	out := append([]setupCountry(nil), list...)
	idx := make(map[string]setupCountry, len(out))
	codes := make([]string, 0, len(out))
	var other []setupCountry
	for _, c := range out {
		if c.Code == "OTHER" {
			other = append(other, c)
			continue
		}
		idx[c.Code] = c
		codes = append(codes, c.Code)
	}
	countries.SortByName(codes, locale, func(code string) string { return name(idx[code]) })
	res := make([]setupCountry, 0, len(out))
	for _, code := range codes {
		res = append(res, idx[code])
	}
	return append(res, other...)
}

// wizardCountryCodes extracts the codes detectCountry needs, excluding
// "OTHER" — that contract predates ut-docs#660 (detectCountry never treated
// "OTHER" as a real detection target) and is preserved here rather than
// changed.
func wizardCountryCodes(countries []setupCountry) []string {
	codes := make([]string, 0, len(countries))
	for _, c := range countries {
		if c.Code != "OTHER" {
			codes = append(codes, c.Code)
		}
	}
	return codes
}

// keyStoreNameRequired is the wizard error for a blank or placeholder shop
// name; it re-opens the wizard on the shop-name step (ut-docs#3096).
const keyStoreNameRequired = "setup.error.store_name_required"

// keyTillNameRequired is the wizard error for a blank or invalid till name
// (ut-docs#4146: no default till name — the operator names it on step 4).
// An existing key, shared with the pairing dialog's action-neutral wording.
const keyTillNameRequired = "tills.pairing.error.name_required_field"

// keyNameInvalidCharacters is the shared refusal for a name with control,
// line-break or invisible characters (ut-docs#5858, till names ut-docs#5862).
const keyNameInvalidCharacters = "common.error.name_invalid_characters"

// keyStoreNameInvalidChars: a first-boot shop name with a line break, tab or
// hidden character (ut-docs#5894) - the Shop name card's own message. A var
// from storeNameErrorKey, not a string const: TestSettingScope_EveryUsedKeyIsClassified
// reads a const with this "settings." prefix as a settings key.
var keyStoreNameInvalidChars = storeNameErrorKey(config.ErrStoreNameInvalidChars)

// firstBootStoreName checks a first-boot shop name with config.CheckStoreName
// plus the name field's own placeholder text in the request's language. It
// returns the trimmed name and "", or "" and the wizard error key:
// keyStoreNameInvalidChars for a character refusal, keyStoreNameRequired for
// blank, placeholder or too long (unchanged wording; the field's maxlength
// caps length client-side). Shared by the wizard, the bare POST
// /api/auth/setup and the cloud-pair prefill (ut-docs#3096, #3116, #5894).
func firstBootStoreName(r *http.Request, raw string) (name, errKey string) {
	n, err := config.CheckStoreName(raw)
	switch {
	case errors.Is(err, config.ErrStoreNameInvalidChars):
		return "", keyStoreNameInvalidChars
	case err != nil:
		return "", keyStoreNameRequired
	case strings.EqualFold(n, httpx.T(httpx.RequestLocale(r), "setup.store.placeholder")):
		return "", keyStoreNameRequired
	}
	return n, ""
}

// registerSetup wires the first-boot wizard: language → country (prefills
// currency/tax) → business identity (DE only) → shop name → shop type →
// admin PIN → done. Every step has a sane default; both routes refuse to run
// once an operator exists (they are auth-exempt for exactly that window).
// Finishing lands on /import?welcome=1 (ut-docs#3709), where the new shop
// picks how to fill its catalog: import a file, load sample data, or skip.
func registerSetup(mux *http.ServeMux, d *common.Deps, svc *auth.Service) {
	posRepo := data.NewPOSRepo(d.Db)
	cloud := &setupCloudState{}
	registerSetupCloudPair(mux, d, cloud, uiAllowNets(d))

	renderWizard := func(w http.ResponseWriter, r *http.Request, errKey string, langUnavailableCode string) {
		// Best-effort, matching every other failure this wizard already
		// tolerates below (locale persist, plugin install, store
		// registration) — first boot must never become UNDOABLE because of a
		// transient/edge-case DB read (offline-first's "never blocked"
		// posture extends here too, per review finding N2). The builtin
		// defaults are the exact values setupCountries used to hardcode, so
		// this is a graceful degrade to the pre-#660 behaviour, not a guess.
		countries, err := wizardCountries(r.Context(), d.Db)
		if err != nil {
			logging.L().Errorf("setup wizard: load country settings, falling back to builtin defaults: %v", err)
			countries = builtinSetupCountries()
		}
		data := map[string]any{
			"countries": sortSetupCountries(r, countries),
			"shopTypes": setupShopTypes,
			// ut-docs#6332 S7: the tile group shared with the Settings pick step.
			"shopTypeTiles": renderShopTypeTiles(w, r, shopTypeTiles(d, httpx.ResolveLocale(w, r), "")),
			"errKey":        errKey,
			"terms":         termsSignFields(setupTermsAsk(httpx.ResolveLocale(w, r))), // step 11
			// ut-docs#3706: optional, catalogue-driven suggestions (neutral
			// `shop_types` field); empty when offline or nothing is published.
			"shopTypeSuggestions": shopTypeSuggestionViews(r.Context(), d),
			// Matches the wizard's pre-#590 default (tax-inclusive on) for the
			// case nothing was detected — only overridden below when a country
			// actually matches, same as the country step's own @change handler
			// leaves taxinc alone until a real selection changes it.
			"detectedTaxInclusive": true,
		}
		// Which country the wizard opens on:
		//   - GET → the OS-detected one (ut-docs#590). Detected fresh on every
		//     render: this wizard has no server-side draft state between steps,
		//     so a full-page reload naturally re-detects rather than persisting
		//     a choice the operator hasn't submitted yet. Always freely
		//     changeable in the select below; "" (nothing detected) just leaves
		//     the placeholder.
		//   - POST re-render (PIN error, save failure) → the operator's OWN
		//     submitted pick, never re-detection. They have already been through
		//     the country step, and the hidden currency/tax_rate_pct inputs are
		//     bound to this same x-data: re-detecting here would silently swap a
		//     deliberate "France, 20%" for "Germany, 19%" behind an operator who
		//     is only retyping a mistyped PIN, and the retry would then save the
		//     wrong tax rate without ever showing them the country step again.
		//   - GET carrying ?tax_country= → the country POST
		//     /api/setup/tax-plugin just acted on (see resumeTaxCountry
		//     below). Same "never re-detect over the operator's own pick"
		//     reasoning as the POST branch.
		code := detectCountry(wizardCountryCodes(countries))
		// ADR-0166: the wizard nonce, and a held cloud pairing's shop facts
		// (country/currency win over OS detection on a GET).
		data["setupNonce"] = cloud.ensureNonce()
		held := cloud.current()
		if held != nil {
			shop := cloudShopView(r, held, countries)
			data["cloudShop"] = shop
			if shop.HasName {
				data["storeName"] = shop.Name
			}
			data["tillName"] = held.tillName
			if shop.HasCountry && r.Method == http.MethodGet {
				code = shop.CountryCode
			}
		}
		if r.Method == http.MethodPost {
			code = strings.ToUpper(strings.TrimSpace(r.PostFormValue("country")))
		}
		// ut-docs#1180: ADR-0025 decision 4 — a fiscal (tax) plugin match,
		// PROMPTED never silently installed. Same TTL-cached-catalog
		// posture as installableLangs just above.
		//
		// ADR-0172: the tile is no longer tied to one hard-coded country.
		// One tile is rendered per country the catalog names a prompted
		// (not auto-installable) tax listing for, and step 3 reveals the one
		// for the country the operator actually picks (client-side, no
		// round-trip), so a hand-picked country never depends on the
		// OS-detected one at first load (ut-docs#1460). A country whose
		// listing is eligible for the automatic install has no tile and no
		// step: the plugin installs itself when setup finishes.
		//
		// Bounded and cached like installableLangs' own catalog fetch just
		// above, and never on the checkout path, so this doesn't violate
		// offline-first. Since ut-docs#1512 an unreachable catalog also puts
		// the (Offline) tile's markup in the DOM for the one country whose
		// step already hosts the fiscal identity form.
		taxPlugins := setupInstallableTaxPlugins(r.Context(), d)
		data["installableTaxPlugins"] = taxPlugins
		// The countries whose step 3 has something to show: the fiscal
		// identity form's country plus every country with a tile. Step 2's Next
		// skips step 3 for any other country.
		stepCountries := []string{tseProvisionCountry}
		for _, t := range taxPlugins {
			if !slices.Contains(stepCountries, t.Country) {
				stepCountries = append(stepCountries, t.Country)
			}
		}
		data["taxStepCountries"] = stepCountries
		data["tseCountry"] = tseProvisionCountry
		for _, t := range taxPlugins {
			// ut-docs#3244: the operator's consent is queued and the tile
			// shows a not-yet-installable state: say so.
			if t.Offline && setupTaxPluginQueued(r.Context(), d, t.Country) {
				// ut-docs#3243: offline, and the operator already consented (a
				// reload, or a resume without the redirect's query param) —
				// show the queued note, not a fresh "Install when online" offer.
				t.Pending = true
			}
		}
		// ut-docs#3244: a country with no tile but a still-queued consent
		// (the catalog publishes no listing, #3210 keeps the spec pending):
		// step 3 says so.
		queued := []string{}
		pending, _ := loadPendingBasePlugins(r.Context(), d)
		for _, sp := range pending {
			if sp.CanonicalType == "tax" && sp.Prompted && !slices.ContainsFunc(taxPlugins, func(t *installableTaxPlugin) bool { return t.Country == sp.Market }) && setupTaxPluginQueued(r.Context(), d, sp.Market) {
				queued = append(queued, sp.Market)
			}
		}
		data["taxPluginQueuedCountries"] = queued
		// ut-docs#1180 (review): POST /api/setup/tax-plugin redirects back
		// here after an explicit install tap. Its tile lives on step 3, not
		// step 1 like the language tiles, so a bare /setup redirect would
		// drop the operator at step 1 with the country re-derived from OS
		// detection — silently discarding the country they picked themselves
		// (a Pi imaged in English whose operator chose DE by hand loses it)
		// along with anything typed on step 3. Carry it back over the
		// redirect as a query param instead — no stored state, same posture
		// as install_pending — and resume on the step the button lives on.
		// Only a country that is BOTH a real wizard country and has something on
		// step 3 (stepCountries) is honoured, so the param can't steer the wizard anywhere the tile
		// itself couldn't.
		resumeTaxCountry := ""
		if r.Method == http.MethodGet {
			if q := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("tax_country"))); q != "" {
				for _, c := range wizardCountryCodes(countries) {
					if c == q && slices.Contains(stepCountries, q) {
						code, resumeTaxCountry = q, q
						break
					}
				}
			}
		}
		if code != "" {
			for _, c := range countries {
				if c.Code == code {
					data["detectedCountry"] = c.Code
					data["detectedCurrency"] = c.Currency
					if shop, ok := data["cloudShop"].(cloudShop); ok && shop.Currency != "" {
						data["detectedCurrency"] = shop.Currency
					}
					data["detectedTaxRate"] = c.TaxRate
					data["detectedTaxInclusive"] = c.TaxInclusive
					break
				}
			}
		}
		if langUnavailableCode != "" {
			data["detectedLangCode"] = langUnavailableCode
		}
		// ut-docs#1092: catalog languages installable from step 1. Served
		// from the package-level TTL cache; the fetch itself is bounded
		// (setupLanguageCatalogFetchTimeout), so this render never hangs on
		// the marketplace, and an unreachable catalog degrades to
		// bundled-only plus a "more languages once connected" note.
		langs, catalogUnavailable := setupInstallableLanguages(r.Context(), d)
		data["installableLangs"] = langs
		data["langCatalogUnavailable"] = catalogUnavailable
		// install_pending: set by POST /api/setup/language's failure redirect
		// (query param, not stored state) — shows the "still installing in
		// the background" note once, on the page that redirect lands on.
		if p := r.URL.Query().Get("install_pending"); isPlausibleLocale(p) {
			data["installPendingLang"] = p
		}
		// tax_plugin_pending: set by POST /api/setup/tax-plugin's failure
		// redirect (query param, not stored state) — shows the "still
		// installing in the background" note once, on the page that
		// redirect lands on. Mirrors install_pending above.
		if r.URL.Query().Get("tax_plugin_pending") == "1" {
			data["taxPluginPending"] = true
		}
		// tax_plugin_skip_ack: set by POST /api/setup/tax-plugin-skip's
		// redirect (ut-docs#1506) — distinct from tax_plugin_pending above,
		// which only ever fires from a FAILED install attempt. This one means
		// the operator explicitly skipped a fiscal plugin the tile called
		// required; startStep below sends them on to step 4 (where "Skip for
		// now" always meant to land them), not back to step 3, while still
		// surfacing the stronger skip_warning copy on the step they land on.
		data["taxResumeCountry"] = resumeTaxCountry
		// The tax tile's round-trip hands step 2's city back
		// (taxResumeCityParam); only with a honoured tax resume, and only a
		// usable place name.
		if resumeTaxCountry != "" {
			if city, errKey := setupCity(r.URL.Query().Get("city"), true); errKey == "" && city != "" {
				data["city"] = city
			}
		}
		taxPluginSkipAck := resumeTaxCountry != "" && r.URL.Query().Get("tax_plugin_skip_ack") == "1"
		data["taxPluginSkipped"] = taxPluginSkipAck
		// Which step an error re-render lands on: business-identity errors
		// (setup.error.tse_*) belong to step 3, everything else (PIN, save)
		// to the PIN step (6). On a POST re-render the identity fields the
		// operator already typed are echoed back so a tax-number typo
		// doesn't cost them the whole step (the template attribute-escapes
		// these; same trust level as the country echo above).
		errStep := 6
		if strings.HasPrefix(errKey, "setup.error.tse_") {
			errStep = 3
		}
		if errKey == keyStoreNameRequired || errKey == keyStoreNameInvalidChars || errKey == keyTillNameRequired || errKey == keyNameInvalidCharacters || errKey == keyTillNameTooLong {
			errStep = 4 // the shop/till-name step (ut-docs#3096, ut-docs#4146)
		}
		if errKey == keyCloudExpired {
			errStep = 1 // the pairing is gone: start over
		}
		if errKey == keyCityRequired || errKey == keyCityInvalid {
			errStep = 2 // ut-docs#7717: the town or city sits under the country tiles
		}
		if strings.HasPrefix(errKey, keyDetailsErrPrefix) {
			errStep = 9 // ut-docs#7720: the shop-details step
		}
		if errKey == msgTermsTickRequired || errKey == msgTermsNameRequired || errKey == msgTermsChanged {
			errStep = 11 // ADR-0289: the terms
		}
		if errKey == "setup.error.save_failed" {
			errStep = 7 // ut-docs#6929: retry in place, next to "Start selling"
		}
		data["errStep"] = errStep
		// startStep is the step the wizard actually opens on: an error
		// re-render lands on errStep, an explicit tax-plugin skip (ut-docs#1506)
		// moves on to step 4, a tax-plugin install round-trip returns to step
		// 3 (the Germany-only business-identity step its tile lives on), and
		// everything else starts at 1.
		startStep := 1
		switch {
		case errKey != "":
			startStep = errStep
		case taxPluginSkipAck:
			startStep = 4
		case resumeTaxCountry != "":
			startStep = 3
		case held != nil:
			startStep = 8 // ADR-0166 §4: a held pairing reopens "Your shop"
		}
		data["startStep"] = startStep
		if r.Method == http.MethodPost {
			data["tseLegalName"] = strings.TrimSpace(r.PostFormValue("tse_legal_name"))
			data["tseOwnerName"] = strings.TrimSpace(r.PostFormValue("tse_owner_name"))
			data["tseTaxNumber"] = strings.TrimSpace(r.PostFormValue("tse_tax_number"))
			data["tseAddress"] = strings.TrimSpace(r.PostFormValue("tse_address"))
			// ut-docs#3096: a re-render (any error) keeps the shop and till
			// names from step 4. Dropping them let a PIN typo end with the
			// shop still called "My Store".
			// A refused placeholder ("My Store") is not echoed back, so
			// Next stays disabled until a real name is typed.
			if errKey != keyStoreNameRequired && errKey != keyStoreNameInvalidChars {
				data["storeName"] = strings.TrimSpace(r.PostFormValue("store_name"))
			}
			// ut-docs#4146: likewise a refused till name (a control
			// character, too long) is not echoed: the field would look
			// filled while every resubmit fails with "required".
			if errKey != keyTillNameRequired && errKey != keyNameInvalidCharacters && errKey != keyTillNameTooLong {
				data["tillName"] = strings.TrimSpace(r.PostFormValue("till_name"))
			}
			// ut-docs#7717/#7720: the typed city and details are kept on
			// every re-render (UX: the operator never retypes them).
			data["city"] = strings.TrimSpace(r.PostFormValue("city"))
			det := setupDetailsFromForm(r)
			data["details"] = detailsView(det)
			if r.PostFormValue("share_details_shown") == "1" {
				data["shareChecked"] = r.PostFormValue("share_details") == shopdetails.SharingOn
			}
			if errStep == 9 {
				if _, f, _ := shopdetails.Normalize(det); f != "" {
					data["detailsErrField"] = f
				}
			}
		}
		if _, ok := data["shareChecked"]; !ok {
			data["shareChecked"] = true // ADR-0238 d2: ticked by default
		}
		if _, ok := data["details"]; !ok {
			data["details"] = detailsView(shopdetails.Details{})
		}
		// The wizard keeps the step short: line 1, line 2 and the contact fields; the
		// company, lines 3 and 4 and the region are filled in Settings > Shop details.
		var wizSpecs []detailFieldSpec
		for _, sp := range detailFieldSpecs() {
			if sp.Extra || sp.Name == "company" || sp.Name == "region" {
				continue
			}
			wizSpecs = append(wizSpecs, sp)
		}
		data["detailFields"] = wizSpecs
		// ut-docs#3872: plugin panels for setup.wizard.steps, asked in
		// parallel within the 2 s slot budget; "" when none answers.
		data["pluginSlot"] = renderSetupSlot(r, d, httpx.RequestLocale(r))
		httpx.RenderPartial("ui/pages/setup.html", data)(w, r)
	}

	mux.HandleFunc("GET /setup", func(w http.ResponseWriter, r *http.Request) {
		firstBoot, err := svc.NeedsFirstBoot(r.Context())
		if err != nil {
			// The first-boot wizard renders via RenderPartial with its own
			// standalone template (no base.html/nav rail; see setup.html),
			// before enrollment state even exists — httpx.RenderError's
			// operator layout doesn't apply here, and there's no sale
			// screen yet to route "Back to sale" to.
			http.Error(w, "setup unavailable", http.StatusInternalServerError) // page-error:allow pre-enrollment wizard has no base layout to render into
			return
		}
		if !firstBoot {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}

		// Language detection (ut-docs#590): only on a genuinely first visit —
		// no explicit ?lang= yet and no ut_lang cookie from an earlier visit —
		// so detection is a one-time default, never a re-nagging lock, exactly
		// per the card's requirement. An available detected language redirects
		// through the existing ?lang= mechanism (same one the step-1 language
		// buttons already use), which sets the cookie and re-renders; an
		// unavailable one falls through to render with a "coming soon" note.
		_, hasQueryLang := r.URL.Query()["lang"]
		// ut-docs#2135: a cookie that EXISTS but is no longer valid (recorded
		// against a superseded shop default or generation) is ignored when
		// resolving the locale, so it must not count as "an earlier visit"
		// here either — otherwise a stale jar suppresses detection and the
		// wizard renders its fallback language with nothing having chosen it.
		_, hasOverride := httpx.LocaleOverride(r)
		langUnavailableCode := ""
		if !hasQueryLang && !hasOverride {
			code, available := detectLanguage()
			if available {
				// ut-docs#1180 (CI-discovered): this used to redirect to a
				// bare "/setup?lang="+code, discarding every other query
				// param on the request — invisible in any environment where
				// $LANG/$LC_ALL is unset (detectLanguage returns
				// available=false and this branch never runs at all), which
				// is why it passed locally and in review but failed in CI's
				// runner (LANG=en_US.UTF-8, so this branch fires on the very
				// first GET). It silently dropped ?tax_country=/
				// ?tax_plugin_pending=1 on a first-ever visit with no
				// ut_lang cookie yet — exactly a fresh install's first click
				// of the new tax-plugin install button. Preserve the
				// original query string and only set/overwrite lang, so this
				// redirect stays transparent to tax_country today and to
				// whatever else a future step round-trips through GET
				// /setup tomorrow.
				q := r.URL.Query()
				q.Set("lang", code)
				http.Redirect(w, r, "/setup?"+q.Encode(), http.StatusSeeOther)
				return
			}
			// ut-docs#1110: a language the marketplace catalog already offers
			// is NOT "genuinely unavailable" — it must never pair the "we
			// don't have de yet" note with a working de install tile on the
			// very same screen (the card's own headline scenario,
			// reproduced by a second mechanism). Checking here is a cache
			// hit, not a second network round-trip: setupInstallableLanguages
			// serves the same TTL cache renderWizard reads from a few lines
			// into its own call below.
			langs, _ := setupInstallableLanguages(r.Context(), d)
			catalogHasCode := false
			for _, l := range langs {
				if baseLang(l.Locale) == code {
					catalogHasCode = true
					break
				}
			}
			if code != "" && !catalogHasCode {
				langUnavailableCode = code
				// Best-effort, per this wizard's standing pattern (see the
				// base-plugin install in POST /api/setup): a failed write
				// here must never block
				// rendering the wizard itself. Recorded for ut-docs#589's
				// child 3 (auto-file a board ticket for a missing language).
				if err := d.Settings.Set(r.Context(), "setup.detected_lang_unavailable", code); err != nil {
					logging.L().Errorf("setup wizard: persist detected unavailable locale: %v", err)
				}
			}
		}
		renderWizard(w, r, "", langUnavailableCode)
	})

	// ut-docs#1092: install a marketplace catalog language from the wizard's
	// step 1. Same auth-exempt, NeedsFirstBoot-gated tier as POST /api/setup
	// (pre-provisioning — no admin session exists yet). Not a /self-order
	// route, so the kiosk-engine guard doesn't apply.
	mux.HandleFunc("POST /api/setup/language", setupLanguageInstallHandler(d, svc))

	// ut-docs#1180: install a marketplace tax-capability plugin from the
	// wizard's Germany-only business-identity step (ADR-0025 decision 4 —
	// prompted, never silent). Same auth-exempt, NeedsFirstBoot-gated tier as
	// POST /api/setup/language above.
	mux.HandleFunc("POST /api/setup/tax-plugin", setupTaxPluginInstallHandler(d, svc))

	// ut-docs#1506: the same step's "Skip for now" action, when it's leaving
	// the fiscal plugin above uninstalled — queues the SAME background retry
	// the install handler's failure branch does, so "we'll keep retrying"
	// holds regardless of which door the operator left through. Same
	// auth-exempt, NeedsFirstBoot-gated tier.
	mux.HandleFunc("POST /api/setup/tax-plugin-skip", setupTaxPluginSkipHandler(d, svc))

	// ut-docs#1165: step 1's background "a newer version exists — update
	// before continuing?" check and its explicit apply action. Same
	// auth-exempt, NeedsFirstBoot-gated tier as POST /api/setup/language
	// above — no admin session exists yet at first boot, so the manager-gated
	// POST /api/update/check + /api/update/apply (update_api.go) can't be
	// reused directly here.
	mux.HandleFunc("POST /api/setup/update-check", setupUpdateCheckHandler(d, svc))
	mux.HandleFunc("POST /api/setup/update-apply", setupUpdateApplyHandler(d, svc))
	mux.HandleFunc("GET /api/setup/update-status", setupUpdateStatusHandler(d, svc))
	mux.HandleFunc("POST /api/setup/update-stop", setupUpdateStopHandler(svc))

	mux.HandleFunc("POST /api/setup", func(w http.ResponseWriter, r *http.Request) {
		firstBoot, err := svc.NeedsFirstBoot(r.Context())
		if err != nil || !firstBoot {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		_ = r.ParseForm()

		// ADR-0166 §4: the cloud path. Guarded like cloud-pair; the held
		// pairing's shop facts replace the posted ones.
		var cloudHeld *heldCloudPairing
		cloudSyncing, cloudPairFailed := false, false
		if r.PostFormValue("cloud_paired") == "1" {
			if !cloud.guard(uiAllowNets(d), w, r) {
				return
			}
			if cloudHeld = cloud.current(); cloudHeld == nil {
				renderWizard(w, r, keyCloudExpired, "")
				return
			}
			applyCloudShop(r, d, cloudHeld)
		}

		pin, pin2 := r.PostFormValue("pin"), r.PostFormValue("pin_confirm")
		if auth.ValidatePINFormat(pin) != nil {
			renderWizard(w, r, "auth.error.pin_format", "")
			return
		}
		if pin != pin2 {
			renderWizard(w, r, "auth.error.pin_mismatch", "")
			return
		}
		hash, err := auth.HashPIN(pin)
		if err != nil {
			renderWizard(w, r, "auth.error.pin_format", "")
			return
		}

		// Germany-only TSE business identity (ADR-0053, ut-docs#802):
		// validated up front, with the other pre-persist validations — a
		// partial or malformed submission re-renders the wizard on the
		// business-identity step before anything is saved. An entirely
		// blank step (skipped — the free tier brings its own fiscalisation,
		// ADR-0045) and a non-DE country both come back as a clean zero
		// identity with no error.
		tseIdentity, tseErrKey := parseTSEIdentityForm(r.Form.Get("country"), r.PostFormValue)
		if tseErrKey != "" {
			renderWizard(w, r, tseErrKey, "")
			return
		}

		// ut-docs#3096: the shop must be named — never left as migration
		// 001's seeded "My Store", the cloud's default, or the step's own
		// placeholder text. Checked with the other pre-persist validations,
		// so a refusal saves nothing.
		storeName, storeErrKey := firstBootStoreName(r, r.PostFormValue("store_name"))
		if storeErrKey != "" {
			renderWizard(w, r, storeErrKey, "")
			return
		}
		// ut-docs#4146: the till is named too — no "Till 1" default. Same
		// strict rule as the cloud's rename_till (validateTillName), and
		// checked before anything is persisted.
		tillName, tillNameErr := validateTillName(r.PostFormValue("till_name"))
		if tillNameErr != nil {
			renderWizard(w, r, tillNameErrKey(tillNameErr), "")
			return
		}
		// ut-docs#7717 (ADR-0238 d1): the town or city is required on step 2,
		// except for a cloud-paired shop whose country came from my. (step 2
		// is skipped there; the "Name your shop" gate asks later).
		city, cityErrKey := setupCity(r.PostFormValue("city"), cloudHeld != nil && cloudSkipsCountry(r, d, cloudHeld))
		if cityErrKey != "" {
			renderWizard(w, r, cityErrKey, "")
			return
		}
		// ut-docs#7720 (ADR-0238 d2): the optional details step. Skipped (its
		// fieldset disabled, nothing posted) or left empty records nothing.
		details, sharing, detailsErrKey := setupDetails(r)
		if detailsErrKey != "" {
			renderWizard(w, r, detailsErrKey, "")
			return
		}

		// ADR-0289: the installer accepts the terms for the shop, or sets the till up
		// without the cloud. The wizard asks for one of the two; a request
		// without an answer records nothing, and the cloud asks later if the shop
		// uses its service.
		terms := setupTermsAsk(httpx.RequestLocale(r))
		answer := r.PostFormValue("terms_answer")
		if d.Cfg != nil && d.Cfg.Demo {
			answer = ""
		}
		signed, nameOK := signedName(r.PostFormValue("signed_name"))
		if answer == termsAnswerAccept {
			switch {
			case r.PostFormValue("dpa_version") != terms.DPAVersion:
				renderWizard(w, r, msgTermsChanged, "")
				return
			case !nameOK:
				renderWizard(w, r, msgTermsNameRequired, "")
				return
			case !termsTicked(r):
				renderWizard(w, r, msgTermsTickRequired, "")
				return
			}
		}

		// ut-docs#6929: a persist failure re-renders the wizard banner on the
		// "Start selling" step (retry in place; NeedsFirstBoot stays true until a
		// PIN is set and ensureFirstBootAdmin reuses an existing admin) instead
		// of a bare text/plain 500 the desktop shell shows as a dead page. The
		// log names the step; it never carries the PIN, hash or token.
		failSetup := func(step string, err error) {
			logging.L().Errorf("setup wizard: %s: %v", step, err)
			renderWizard(w, r, "setup.error.save_failed", "")
		}

		// Locale/currency/tax — same application path as /api/settings/save.
		st := d.CurrentState()
		// web/ui/pages/setup.html's currencyTouched only flips true on a
		// genuine tap on a country tile — see the ut-docs#970 comment just
		// below for why a submitted non-blank currency alone proves nothing.
		currencyTouched := r.Form.Get("currency_touched") == "1"
		if v := strings.TrimSpace(r.Form.Get("currency")); v != "" && httpx.IsKnownCurrency(v) {
			st.Currency = v
			// Only mark confirmed (ut-docs#970) when the operator actually
			// interacted with the country select — country/currency start
			// PRE-FILLED from OS locale + timezone detection (ut-docs#590),
			// not from a choice, so a submitted non-blank value alone proves
			// nothing (review finding F3: this originally marked confirmed
			// on every completed wizard run, since the field is essentially
			// never blank).
			if currencyTouched {
				if err := d.Settings.Set(r.Context(), common.KeyCurrencyConfirmed, "true"); err != nil {
					failSetup("persist currency confirmed", err)
					return
				}
			}
		}
		if v := strings.TrimSpace(r.Form.Get("country")); v != "" {
			st.Country = v
			// ut-docs#1027: derive the locale from the country's own
			// country_settings row, server-side — never trust a client-
			// posted locale value for this (this endpoint is auth-exempt
			// during first boot). Blank DefaultLocale (OTHER, or a country
			// with no mapped default) leaves st.Locale exactly as
			// CurrentState() seeded it, same leave-alone contract as
			// currency/tax_rate_pct/tax_inclusive above.
			//
			// Review finding (blocker): plain UI text gracefully falls back
			// to English via I18n.T() when a language pack isn't installed
			// yet, but store.locale ALSO drives httpx.IsRTL (page direction)
			// and httpx.LocalizeDigits (number rendering) immediately and
			// unconditionally — neither has a translation-missing fallback.
			// An RTL locale (fa/ar/ur/...) whose base language isn't
			// actually installed would silently mirror the whole UI and
			// switch to Perso-/Eastern-Arabic digits while still showing
			// English text — worse than today's en-US, not better. A
			// non-RTL locale is always safe to preset (Latin digits, LTR
			// either way), which covers this card's own headline case (DE)
			// unconditionally; an RTL one only presets once its base
			// language is already available.
			if cs, ok, csErr := data.NewCountrySettingsRepo(d.Db).Get(r.Context(), v); csErr == nil && ok && localeSafeToPreset(cs.DefaultLocale) {
				st.Locale = cs.DefaultLocale
			}
		}
		// Percent 0–100, fractional allowed ("8.1", "8,1"): ut-docs#3259.
		if v := r.Form.Get("tax_rate_pct"); v != "" {
			if bp, ok := taxrate.ParsePercent(v); ok {
				st.TaxRateBP = bp
			}
		}
		st.TaxInclusive = r.Form.Get("tax_inclusive") != "off"
		if err := common.SaveState(r.Context(), d.Settings, st); err != nil {
			if errors.Is(err, common.ErrStateStale) {
				renderWizard(w, r, settingsRefreshingKey, "")
				return
			}
			renderWizard(w, r, "setup.error.save_failed", "")
			return
		}
		d.SetState(st)
		if cloudHeld != nil {
			persistCloudShopCurrency(r, d, cloudHeld)
		}
		common.InitCurrencyFromState(st)
		// First-run setup: a new till, so the data file's decimals.
		markCurrencyChosen(r.Context(), d.Settings, st.Currency)
		// ut-docs#1027: live-apply the just-derived locale, same posture as
		// InitCurrency above — SetDefaultLocale no-ops on an empty value, so
		// this is safe even when no country matched (st.Locale left at
		// CurrentState()'s own seed).
		httpx.SetDefaultLocale(st.Locale)
		// ut-docs#2135: finishing the wizard is the shop stating its
		// language, so it retires the wizard's OWN step-1 ?lang= cookie
		// along with any other. That cookie used to win for this browser
		// and is why the bug existed: a shop clicked through setup in
		// English, and the till rendered English for a year afterwards
		// while Settings said German. The cost is deliberate and worth
		// naming — an operator who picked a language for THEMSELVES in
		// step 1, different from the shop's, has to pick it again after
		// setup (Menu → language, or ?lang=). The shop's own setting
		// winning is the whole point of the card.
		retireLocaleOverrides(r.Context(), d.Settings)
		// Both engines: the kiosk's separate instance (ut-docs#449) must see
		// the same tax config or it would silently charge stale rates.
		applyEngineConfig(r.Context(), d)
		// ADR-0275: the starter tax codes migration 001 seeds carry UK rates;
		// make them the shop's country's (a German shop sold at 20 %,
		// 2026-12-20). Only on a till that has never sold, never fatal.
		applyStarterTaxCodesAtSetup(r.Context(), d.Db, st, "setup")

		if err := d.Settings.Set(r.Context(), "store.name", storeName); err != nil {
			failSetup("store.name", err)
			return
		}
		if err := d.Settings.Set(r.Context(), "till.name", tillName); err != nil {
			failSetup("till.name", err)
			return
		}
		if city != "" {
			if err := d.Settings.Set(r.Context(), shopdetails.KeyCity, city); err != nil {
				failSetup("store.city", err)
				return
			}
		}
		if sharing != "" {
			if err := d.Settings.SetMany(r.Context(), shopDetailsSettings(details, sharing, time.Now())); err != nil {
				failSetup("shop details", err)
				return
			}
		}
		// Shop type (ut-docs#539, ADR-0026). On the cloud path applyCloudShop
		// already replaced the posted value with the cloud's (ADR-0171 §4).
		if err := saveSetupShopType(r.Context(), d, r.Form.Get("shop_type")); err != nil {
			failSetup("shop type", err)
			return
		}
		// Before anything below can register this till: the registration sends it.
		if answer == termsAnswerAccept {
			if err := d.Settings.Set(r.Context(), enroll.KeyTermsSignedName, signed); err != nil {
				failSetup("terms name", err)
				return
			}
			if err := enroll.RecordTermsAcceptanceOf(r.Context(), d.Settings, httpx.RequestLocale(r), terms.DPAVersion); err != nil {
				failSetup("terms acceptance", err)
				return
			}
		}
		if err := d.Settings.Set(r.Context(), "setup.completed", "true"); err != nil {
			failSetup("setup.completed", err)
			return
		}
		// ut-docs#7720: when setup finished; the one shop-details reminder
		// waits a day after it (best effort: a missing value only lets the
		// reminder show sooner).
		if err := d.Settings.Set(r.Context(), keySetupCompletedAt, time.Now().UTC().Format(time.RFC3339)); err != nil {
			logging.L().Warnf("setup wizard: remember when setup finished: %v", err)
		}
		if r.PostFormValue("night_update_asked") == "1" {
			markNightUpdateAsked(r.Context(), d) // ut-docs#9054: the wizard's step 10 asked
		}
		// ADR-0238 d4 (legal #7716 H1): the last screen showed notice v3 and
		// this is its Finish, so record it before anything below (the
		// base-plugin install's lazy register) can contact the cloud.
		if err := enroll.MarkNoticeShown(r.Context(), d.Settings, time.Now()); err != nil {
			logging.L().Errorf("setup wizard: remember that the registration notice was shown: %v", err)
		}

		// A fresh till needs a real usable register the moment onboarding
		// finishes, not just an admin user — the Shifts page's register
		// picker is driven entirely from real `registers` rows, and without
		// one Open Shift 500s on a FK constraint failure (ut-docs#429).
		if _, err := posRepo.EnsureRegister(r.Context()); err != nil {
			failSetup("ensure register", err)
			return
		}

		// Admin operator + session — the same first-boot semantics as
		// POST /api/auth/setup (which stays as the bare fallback).
		adminID, err := ensureFirstBootAdmin(r, svc)
		if err != nil {
			failSetup("ensure admin", err)
			return
		}
		if err := svc.Repo().SetUserPIN(r.Context(), adminID, hash); err != nil {
			failSetup("set pin", err)
			return
		}
		finishSetupWindowMode(r.Context(), d)
		token, err := svc.CreateSession(r.Context(), adminID)
		if err != nil {
			failSetup("create session", err)
			return
		}
		now := time.Now().UTC().Format(time.RFC3339)
		_ = posRepo.InsertAudit(r.Context(), nil, adminID, "user", adminID, "first_boot_setup",
			map[string]string{"via": "wizard", "country": st.Country, "currency": st.Currency}, now, "")
		recordSetupNoticeRead(r.Context(), d, posRepo, adminID, r.PostFormValue("notice_read") == "1", httpx.RequestLocale(r), time.Now(), now)
		if sharing != "" {
			// ADR-0238 d2: the till-side sharing record, field names only.
			_ = posRepo.InsertAudit(r.Context(), nil, adminID, "settings", shopdetails.KeySharing, auditShopDetailsSharing,
				shopDetailsAuditPayload(details, sharing), now, "")
		}
		setSessionCookie(w, token, int(auth.SessionTTL.Seconds()))

		if cloudHeld == nil {
			// A stale hold (a pairing the owner abandoned for a standalone
			// setup) must not suppress this till's own registration.
			cloud.drop()
		}

		// Country base-plugin auto-install (ut-docs#591): best-effort —
		// persists the pending list before any network attempt, then makes
		// one short-timeout synchronous attempt; either way this never
		// blocks or fails the wizard's own response. A no-op for a country with nothing mapped.
		installBasePluginsForSetup(r.Context(), d, st.Country)

		// ut-docs#3706: the shop-type step's optional suggestion installs only
		// when the operator ticked it (nothing posted otherwise). Best effort,
		// never queued: skipping or failing leaves no trace.
		installShopTypeSuggestionForSetup(r.Context(), d, strings.TrimSpace(r.Form.Get("shop_type")), r.Form.Get("suggest_plugin"))

		// ut-docs#4259: the new shop starts with its gift voucher item,
		// named in the shop's language. After the base-plugin install, so
		// a language pack that just arrived names it. Best-effort, like
		// the install: a failure never fails the wizard, and the owner
		// can still add one in Catalog → Type.
		seedDefaultGiftVoucherItem(r.Context(), d, st.Locale)

		// ut-docs#3992: the boot back-fill ran before the wizard saved the
		// country; re-normalise customers.phone_e164 for it, in the background.
		startCustomerPhoneE164BackfillForCountryChange(d)

		// Eager store registration on explicit opt-in (ADR-0071, ut-docs#879):
		// same best-effort posture as the base-plugin install above — the
		// choice is persisted BEFORE the one time-boxed network attempt, the
		// attempt itself never blocks or fails the wizard's response, and a
		// "no"/absent answer changes nothing about today's lazy registration.
		// Truthy check matches the telemetry checkbox convention
		// (settings_page.go): "on" from the checkbox, "1" as the alternative.
		// ut-docs#6663: a till that has not traded sets its receipt prefix (also
		// its invoice series) once, here, whichever path finished the wizard.
		setFirstReceiptPrefix(r.Context(), d, posRepo, cloudHeld)

		if cloudHeld != nil {
			// ADR-0166 §4 step 6: the seed above is written, so persist the
			// credential now and ask for a check-in. Pairing already
			// registered the till: no ADR-0071 question on this path.
			// A failure cannot be retried here: setup is complete, so the
			// first-boot gate closes this wizard. The code is spent; the
			// welcome page says so and Settings -> Tills pairs again with
			// a new code.
			// ut-docs#5058 T4: a replacement main till numbers its receipts
			// under its own prefix, whatever the commit's result (the old
			// till is already replaced once /pair answered). First boot: no
			// sale exists yet, so no number is repeated or skipped.
			// ut-docs#5332: the same prefix after "Remove, then add" - the
			// cloud's store.had_main_till says the shop had a main till
			// before, so an ordinary code must not restart at 000000001.
			// No old device id is known there, so none is passed.
			if err := commitCloudPairing(r.Context(), d, cloudHeld.p); err != nil {
				logging.L().Warnf("setup wizard: saving the cloud pairing failed; pair again in Settings: %v", err)
				cloudPairFailed = true
				// Still a brand-new till: the card's lines are true, so park it
				// until the owner pairs again from Settings (ut-docs#5333).
				master := ""
				if cloudHeld.p.Store != nil {
					master = cloudHeld.p.Store.CatalogMaster
				}
				deferNextSteps(r.Context(), d, master)
			} else {
				markJoinedShop(r.Context(), d)
				master := ""
				if cloudHeld.p.Store != nil {
					master = cloudHeld.p.Store.CatalogMaster
				}
				markNextSteps(r.Context(), d, master)
				requestOperatorCheckin(d, operatorCheckinWindow)
				cloudSyncing = true
			}
		}
		if action := map[string]string{termsAnswerAccept: termsnotice.AuditAccepted, termsAnswerWithout: termsnotice.AuditDeclined}[answer]; action != "" {
			if answer == termsAnswerAccept {
				// After the pairing, so the record names the shop and is sent to it.
				if _, err := acceptTermsAsk(r.Context(), d, elevationCheck{ActorID: adminID}, terms, "admin", httpx.RequestLocale(r), true); err != nil {
					logging.L().Warnf("setup wizard: the acceptance record for the cloud was not stored: %v", err)
				}
				publishTermsNotices(r.Context(), d)
			} else if err := enroll.ClearTermsAcceptance(r.Context(), d.Settings); err != nil {
				logging.L().Warnf("setup wizard: an earlier acceptance was not cleared: %v", err)
			}
			if err := posRepo.InsertAudit(r.Context(), nil, adminID, "settings", "terms.notice", action, map[string]any{
				"terms_version": terms.Version, "dpa_version": terms.DPAVersion, "locale": httpx.RequestLocale(r), "role": "admin", "app_version": buildinfo.Version, "at": "setup",
			}, now, ""); err != nil {
				logging.L().Warnf("setup wizard: the answer about the terms was not audited: %v", err)
			}
		}
		// The notice is on the last screen of both paths; a till that just
		// paired already holds an identity, so its loop ends at once.
		registrationAfterSetup(r.Context(), d)
		cloud.finish()
		if cloudSyncing {
			// ut-docs#5127: registration was held until the pairing was
			// saved; a plugin left pending meanwhile retries now, under the
			// paired identity, instead of waiting out the 5-minute tick.
			// Not when saving failed: the retry would then register a
			// till-born store that the owner's re-pair would orphan.
			nudgeBasePluginRetry()
		}

		// German TSE provisioning kickoff (ADR-0053, ut-docs#802): same
		// best-effort posture as the base-plugin install above — the pending
		// state is persisted BEFORE the one time-boxed network attempt, so
		// the wizard finishes with no network and the background retry
		// (StartTSEProvisionRetry) picks it up. A no-op for a non-DE country
		// or a skipped identity step. fiscal.signing_device_configured is NOT touched
		// here — it only ever flips true on confirmed local receipt of the
		// operational credential (applyFiscalTSEReady).
		startTSEProvisioningForSetup(r.Context(), d, st.Country, tseIdentity)

		// ut-docs#3709: the wizard always lands on the import page's welcome
		// mode, where the new shop picks how to fill its catalog (import a
		// file, load sample data, or skip). Sample data and importing used
		// to be wizard steps; both now live on /import only.
		//
		// ut-docs#1174 item D: a definitive TSE kickoff rejection during the
		// wizard's own synchronous attempt (not_configured /
		// subscription_inactive — fast synchronous cloud answers, not
		// flakiness) wins over the welcome page: it is a legal notice, and
		// only the sale screen renders it (index_page.go re-checks the REAL
		// stored state before rendering, so the param can never conjure a
		// warning that isn't true). Carried as a query param, no stored
		// state. A kickoff still pending/transient adds nothing — the
		// background ticker plus Settings already cover it, and /import
		// stays reachable from the catalog's Import button.
		redirectTo := "/import?welcome=1"
		if cloudSyncing {
			redirectTo += "&syncing=1"
		}
		if cloudPairFailed {
			redirectTo += "&pairfail=1"
		}
		if st, err := loadTSEProvisioningState(r.Context(), d); err == nil && st != nil && st.Status == tseStatusKickoffRejected {
			redirectTo = "/?tse_setup=rejected"
		}
		http.Redirect(w, r, redirectTo, http.StatusSeeOther)
	})
}

// seedDefaultGiftVoucherItem creates the new shop's gift voucher item
// (ut-docs#4259), named with catalog.item_type.gift_voucher in locale.
// Logged, never returned: first boot must not fail over it. T falls back
// to English, so a shop whose language pack isn't installed yet gets
// "Gift voucher"; seededGiftVoucherRenamer renames it once the pack
// arrives (ut-docs#4398). Only a key missing from every locale makes T hand back the
// key itself; that creates nothing rather than an item named after it.
// The wizard runs before a till can be paired, so a cloud-master store
// gets it too: its catalogue pull retires it once the cloud brings the
// shop's own (catalogpull.Run, ADR-0162 §4, ut-docs#4494), as an import
// does (ut-docs#4399).
func seedDefaultGiftVoucherItem(ctx context.Context, d *common.Deps, locale string) {
	key := giftVoucherItemNameI18n
	name := httpx.T(locale, key)
	if name == key {
		logging.L().Warnf("setup: gift voucher item not created: no text for %s in %q", key, locale)
		return
	}
	if _, err := data.NewCatalogRepo(d.Db).SeedDefaultGiftVoucherItem(ctx, name); err != nil {
		logging.L().Warnf("setup: gift voucher item not created: %v", err)
	}
}

// setFirstReceiptPrefix gives a new main till its receipt prefix when setup
// finishes (ut-docs#6663, ADR-0166 amendment 2026-11-18), in this order:
//
//  1. the letter prefix the cloud issued in the pair answer
//     (data.store.receipt_prefix, e.g. "A-"): a replacement main till;
//  2. a confirmed replacement, or a shop that had a main till before
//     (store.had_main_till), against a cloud that sent none: the locally
//     derived M<8hex>- (ut-docs#5058 T4, ut-docs#5332);
//  3. otherwise the shop's first main till: "1-", cloud or standalone.
//
// First boot: no sale exists yet, so no number is repeated or skipped.
// A till that already holds a prefix or has traded is never touched.
func setFirstReceiptPrefix(ctx context.Context, d *common.Deps, repo *data.POSRepo, held *heldCloudPairing) {
	prefix := data.FirstMainTillPrefix
	if held != nil {
		st := held.p.Store
		switch {
		case st != nil && st.ReceiptPrefix != "":
			prefix = st.ReceiptPrefix
		case held.p.Replaced != nil:
			prefix = data.ReplacementMainTillPrefix(held.p.DeviceID, held.p.Replaced.DeviceID)
		case st != nil && st.HadMainTill:
			prefix = data.ReplacementMainTillPrefix(held.p.DeviceID, "")
		}
	}
	if _, err := repo.SetFirstReceiptPrefix(ctx, prefix); err != nil {
		logging.L().Warnf("setup wizard: set the till's receipt prefix: %v", err)
	}
}
