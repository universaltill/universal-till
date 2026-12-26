package pages

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/taxrate"
)

// taxCodeRow is one row of the tax-code management table (ut-docs#259):
// percent values pre-formatted for display, and a pre-built hx-vals JSON
// payload for the activate/deactivate toggle button, which resubmits the
// row's full current fields through the SAME POST /api/catalog/tax-codes/
// update endpoint the edit form uses -- there is no separate toggle-only
// endpoint, and no delete endpoint at all (tax_codes.id is FK-referenced by
// items.tax_code_id, 001_init.sql).
type taxCodeRow struct {
	ID              string
	Name            string
	RatePercent     string // raw machine value (data-rate, edit JS)
	RateDisplay     string // locale-formatted for the cell (ut-docs#4281)
	TakeawayPercent string // "" when no takeaway override is pinned
	TakeawayDisplay string // locale-formatted, "" when none (ut-docs#4281)
	IsActive        bool
	ToggleVals      string
	// The saved takeaway rate is not the one charged (takeaway_charge.go):
	// both, for the row's notice and its two buttons. CanChargeSaved is
	// false for a saved 0 %, which the rate switch cannot charge.
	TakeawayDiffers bool
	ChargedDisplay  string
	SavedDisplay    string
	CanChargeSaved  bool
	SavedBP         int // what the two buttons send: the rates they show
	ChargedBP       int
}

// buildTaxCodeRows assembles the table's view rows from the repository's
// TaxCodeView rows.
func buildTaxCodeRows(views []data.TaxCodeView, sw takeawaySwitch, locale string) []taxCodeRow {
	rows := make([]taxCodeRow, 0, len(views))
	for _, v := range views {
		takeawayPct := ""
		if v.TakeawayRateBP != nil {
			takeawayPct = taxrate.FormatPercent(int(*v.TakeawayRateBP))
		}
		takeawayDisplay := ""
		if takeawayPct != "" {
			takeawayDisplay = httpx.FormatPercentDisplay(takeawayPct, locale)
		}
		vals, _ := json.Marshal(map[string]any{
			"id":           v.ID,
			"name":         v.Name,
			"rate":         taxrate.FormatPercent(int(v.RateBP)),
			"takeawayRate": takeawayPct,
			"isActive":     boolToFormFlag(!v.IsActive), // toggle flips the current state
		})
		rate := func(bp int) string { return httpx.FormatPercentDisplay(taxrate.FormatPercent(bp), locale) }
		charged, saved := int(v.RateBP), int(v.RateBP)
		var savedBP *int
		if v.TakeawayRateBP != nil {
			saved = int(*v.TakeawayRateBP)
			savedBP = &saved
		}
		if c := sw.Charged(v.ID, int(v.RateBP)); c != nil {
			charged = *c
		}
		rows = append(rows, taxCodeRow{
			TakeawayDiffers: sw.Differs(v.ID, int(v.RateBP), savedBP),
			ChargedDisplay:  rate(charged),
			SavedDisplay:    rate(saved),
			CanChargeSaved:  saved > 0 || savedBP == nil,
			SavedBP:         saved,
			ChargedBP:       charged,
			ID:              v.ID,
			Name:            v.Name,
			RatePercent:     taxrate.FormatPercent(int(v.RateBP)),
			RateDisplay:     httpx.FormatPercentDisplay(taxrate.FormatPercent(int(v.RateBP)), locale),
			TakeawayDisplay: takeawayDisplay,
			TakeawayPercent: takeawayPct,
			IsActive:        v.IsActive,
			ToggleVals:      string(vals),
		})
	}
	return rows
}

func boolToFormFlag(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// taxCodeFormActive reads the isActive checkbox, same hidden-fallback
// convention internal/pages/catalog/handlers.go's formCheckboxActive uses
// (checked ⇒ the browser submits BOTH the hidden "0" and the checkbox "1",
// hidden-then-checkbox in DOM order) -- reimplemented locally rather than
// exported from that package, since this handler lives in package pages,
// not pages/catalog.
func taxCodeFormActive(r *http.Request) bool {
	vals := r.Form["isActive"]
	if len(vals) == 0 {
		return true // no isActive field submitted at all: default active
	}
	for _, v := range vals {
		if v == "1" {
			return true
		}
	}
	return false
}

// parsePercentToBP parses a percent string ("19", "19.5") into basis
// points for a tax code's rate, through the canonical
// internal/taxrate.ParsePercent (ut-docs#3301; it was its own wrapper over
// httpx.ParsePercentBP until then) -- the same parser the shop default rate
// uses, so the two forms can't drift on what they accept. Rejects
// unparseable, non-finite, negative, and >100% (>10000bp) input as a
// basic sanity bound (ut-docs#259) -- not a real limit on any real tax
// regime, just a guard against a fat-fingered entry silently persisting.
//
// The bound is INCLUSIVE of 100%, deliberately: catimport.ParseTaxRateBP
// (the import-side parser this must agree with) accepts `f > 100` as its
// reject condition, tax_codes.html's input carries max="100", and the
// message the user gets back says "between 0 and 100". Review finding,
// ut-docs#259: this originally rejected `bp >= 10000`, so entering exactly
// 100 was refused with a message that claimed 100 was allowed, and a code
// the CSV importer would happily create could not be re-entered by hand.
// taxrate.ParsePercent's own MaxBP bound (0-10000, inclusive) already
// enforces this.
func parsePercentToBP(val string) (int, error) {
	bp, ok := taxrate.ParsePercent(val)
	if !ok {
		return 0, fmt.Errorf("invalid rate")
	}
	return bp, nil
}

// taxCodeRatesRefusedForCountry reports whether a tax code's rates must be
// refused for the shop's country (ADR-0136 Decision 8, ut-docs#3309) — a
// thin caller over fiscal.AllowedTaxRateSetBP, the neutral per-country
// registry (same shape as RequiresHardGate/RequiresPerSaleDeviceReceipt):
// this handler carries no jurisdiction knowledge of its own, it just asks
// whether the shop's country restricts rates at all, and if so, refuses one
// outside the allowed set. Every country fiscal.AllowedTaxRateSetBP doesn't
// restrict: never refused here.
func taxCodeRatesRefusedForCountry(country string, rateBP int, takeawayBP *int) bool {
	allowed, restricted := fiscal.AllowedTaxRateSetBP(country)
	if !restricted {
		return false
	}
	if !allowed[rateBP] {
		return true
	}
	return takeawayBP != nil && !allowed[*takeawayBP]
}

// parseTaxCodeForm validates the shared create/update submission shape:
// name + rate (required) and takeawayRate (optional, blank => no override).
// Returns an httpStatusError (defined in plugin_settings_page.go, same
// package) carrying the exact status/message to send, so the caller can
// respond directly rather than falling back to a generic 500.
func parseTaxCodeForm(r *http.Request, locale string) (name string, rateBP int, takeawayBP *int, err error) {
	name = strings.TrimSpace(r.Form.Get("name"))
	if name == "" {
		// Localised, not a bare English literal: the page's own JS renders
		// this body verbatim into the form's status line, and a
		// whitespace-only name passes the input's `required` attribute in
		// the browser, so this IS user-reachable. Same key shape every
		// sibling admin CRUD page already uses (locations.error.required,
		// promotions.error.required, tables.error.required). Review
		// finding, ut-docs#259.
		return "", 0, nil, httpStatusError{status: http.StatusBadRequest, msg: httpx.T(locale, "taxcodes.err.name_required")}
	}
	rateBP, perr := parsePercentToBP(r.Form.Get("rate"))
	if perr != nil {
		return "", 0, nil, httpStatusError{status: http.StatusBadRequest, msg: httpx.T(locale, "taxcodes.err.invalid_rate")}
	}
	if raw := strings.TrimSpace(r.Form.Get("takeawayRate")); raw != "" {
		tbp, terr := parsePercentToBP(raw)
		if terr != nil {
			return "", 0, nil, httpStatusError{status: http.StatusBadRequest, msg: httpx.T(locale, "taxcodes.err.invalid_rate")}
		}
		// A takeaway rate equal to the dine-in rate is a no-op override --
		// canonicalize it to "no override" (nil) here, at the one place a
		// human hand-creates or edits a tax code, exactly like
		// import_page.go's CSV-import path already does at parse time
		// (it.HasTakeaway && it.TakeawayRateBP != it.TaxRateBP). Without
		// this, a hand-created 7/7 pair stores an explicit
		// takeaway_rate_basis_points, ExportRows/FindOrCreateTaxCode never
		// canonicalizes it back down, and a later re-import of that same
		// shop's own export (equal pairs normalized to nil by the importer)
		// can't find a match on (rate, takeaway) and creates a SECOND code
		// for the same rate -- abandoning the merchant's original code and
		// silently migrating every item that used it (ut-docs#1013 review
		// finding, generalizing the equal-pair churn ut-docs#536 already
		// fixed on the import side to this write path too).
		if tbp != rateBP {
			takeawayBP = &tbp
		}
	}
	return name, rateBP, takeawayBP, nil
}

// registerTaxCodes mounts the tax-code management UI (ut-docs#259): a
// manager-gated list + create/edit form for tax_codes, plus the
// activate/deactivate toggle -- there is no hard-delete path, since
// tax_codes.id is FK-referenced by items.tax_code_id. Placed in the
// top-level pages package (not pages/catalog) so it can call the unexported
// canPerform gate directly, same as plugin_settings_page.go.
func registerTaxCodes(mux *http.ServeMux, d *common.Deps) {
	repo := data.NewCatalogRepo(d.Db)
	registerStarterTaxCodes(mux, d)

	renderTaxCodesTable := func(w http.ResponseWriter, r *http.Request) {
		views, err := repo.ListAllTaxCodes(r.Context())
		if err != nil {
			// Same repo call and locale key as the GET /catalog/tax-codes
			// handler below, but a distinct call site: this one runs only
			// AFTER a Create/Update write to the same table has already
			// succeeded in this same request, so a schema-level failure can
			// never reach it (the write would have failed first). It is
			// still independently reachable, and covered, via a row the
			// write leaves untouched but the re-read cannot scan --
			// TestTaxCodesAPI_Create_TableRenderErrorIsLocalized (ut-docs#945).
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "taxcodes.err.list_failed", "taxcodes_list_render", err)
			return
		}
		funcs := httpx.FuncsFor(httpx.ResolveLocale(w, r))
		httpx.RenderWith([]string{
			filepath.Join("web", "ui", "partials", "tax_codes_table.html"),
		}, funcs)("tax_codes_table", map[string]any{"TaxCodes": buildTaxCodeRows(views, takeawaySwitchOrNone(r.Context(), d.Db), httpx.ResolveLocale(w, r))})(w, r)
	}

	mux.HandleFunc("GET /catalog/tax-codes", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "tax_code_management") {
			httpx.RenderError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required", nil)
			return
		}
		views, err := repo.ListAllTaxCodes(r.Context())
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "taxcodes.err.list_failed", err)
			return
		}
		funcs := httpx.FuncsFor(httpx.ResolveLocale(w, r))
		taxCodesData := map[string]any{
			"title":     httpx.T(httpx.RequestLocale(r), "page.title.tax_codes"),
			"menuItems": d.MenuSnapshot(),
			"theme":     d.ResolvedTheme(r),
			"TaxCodes":  buildTaxCodeRows(views, takeawaySwitchOrNone(r.Context(), d.Db), httpx.RequestLocale(r)),
			// ut-docs#2095: /catalog/tax-codes is NOT an /items rail section
			// (unlike /catalog, /modifiers, /catalog/option-sets,
			// ut-docs#2090) -- Catalog's Tax codes button opens it as a
			// closable dialog overlay (#tax-codes-modal) floating above the
			// /items shell instead of swapping #items-panel. InItemsShell
			// here means "am I being rendered inside that dialog", not "am I
			// the shell's own panel content" -- so on an htmx fragment
			// request, render just the content block and do NOT also
			// OOB-swap the rail: the rail sits behind the dialog, unchanged,
			// for the whole time the dialog is open.
			"InItemsShell": httpx.IsFragmentSwap(w, r),
		}
		// ADR-0275: starter codes still on another country's rates. Best
		// effort: a read error renders the page without the warning.
		locale := httpx.ResolveLocale(w, r)
		if rows, review, sampleItems, err := starterTaxMismatch(r.Context(), d, locale); err != nil {
			logging.L().Errorf("starter tax codes check: %v", err)
		} else if len(rows) > 0 || len(review) > 0 || sampleItems > 0 {
			taxCodesData["StarterMismatch"] = rows
			taxCodesData["StarterNeedsReview"] = review
			taxCodesData["StarterSampleItems"] = sampleItems
			// Only sample items differ: the warning talks about them, not
			// about tax codes on another country's rates.
			taxCodesData["StarterSampleOnly"] = len(rows) == 0 && len(review) == 0
			taxCodesData["StarterCountryName"] = countryDisplayName(r.Context(), d, locale, d.CurrentState().Country)
		}
		taxCodesData["takeawayTaken"] = takeawayTakenNotice(d, r)
		taxCodesFiles := []string{
			filepath.Join("web", "ui", "layouts", "base.html"),
			filepath.Join("web", "ui", "pages", "tax_codes.html"),
			filepath.Join("web", "ui", "partials", "nav.html"),
			filepath.Join("web", "ui", "partials", "bugreport_panel.html"),
			// ut-docs#2183: base.html now references {{ template "pos_alert" . }}
			// unconditionally — required in this parsed set or executing
			// "base" below (the non-fragment-swap branch) fails at render
			// time, same reasoning as bugreport_panel.html just above.
			filepath.Join("web", "ui", "partials", "pos_alert.html"),
			filepath.Join("web", "ui", "partials", "tax_codes_table.html"),
			filepath.Join("web", "ui", "partials", "takeaway_taken_notice.html"),
			// ut-docs#6125: the dialog head's in-title Lock + exit-to-OS
			// ("dialog_status_inline").
			filepath.Join("web", "ui", "partials", "record_dialog.html"),
		}
		if httpx.IsFragmentSwap(w, r) {
			httpx.RenderWith(taxCodesFiles, funcs)("content", taxCodesData)(w, r)
			return
		}
		httpx.RenderWith(taxCodesFiles, funcs)("base", taxCodesData)(w, r)
	})

	mux.HandleFunc("POST /api/catalog/tax-codes", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "tax_code_management") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		_ = r.ParseForm()
		locale := httpx.ResolveLocale(w, r)
		name, rateBP, takeawayBP, err := parseTaxCodeForm(r, locale)
		if err != nil {
			if se, ok := err.(httpStatusError); ok {
				http.Error(w, se.msg, se.status)
				return
			}
			// Genuinely unreachable via any real request: parseTaxCodeForm
			// (above) always returns either a nil error or one already wrapped
			// as httpStatusError (the branch above) -- there is no code path in
			// its current contract that returns a bare, unwrapped error. Still
			// routed through the localized helper for defensive consistency
			// (never a raw err.Error() on the wire) -- ut-docs#945 review: no
			// dedicated regression test since no real request can reach this.
			common.LogAndLocalizedError(w, r, http.StatusBadRequest, "taxcodes.err.invalid_form", "taxcodes_create_form", err)
			return
		}
		if taxCodeRatesRefusedForCountry(d.CurrentState().Country, rateBP, takeawayBP) {
			http.Error(w, httpx.T(locale, "taxcodes.err.rate_not_de_fiscal"), http.StatusBadRequest)
			return
		}
		if err := createTaxCodeCharged(r.Context(), d.Db, actorIDFor(r), name, rateBP, takeawayBP); err != nil {
			if errors.Is(err, errTakeawayZero) {
				http.Error(w, httpx.T(locale, "taxcodes.err.takeaway_zero"), http.StatusBadRequest)
				return
			}
			if errors.Is(err, data.ErrNameInvalidCharacters) {
				http.Error(w, httpx.T(locale, "common.error.name_invalid_characters"), http.StatusBadRequest)
				return
			}
			if errors.Is(err, data.ErrTaxCodeNameExists) {
				http.Error(w, httpx.T(locale, "taxcodes.err.duplicate_name"), http.StatusBadRequest)
				return
			}
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "taxcodes.err.save_failed", "taxcodes_create_save", err)
			return
		}
		renderTaxCodesTable(w, r)
	})

	mux.HandleFunc("POST /api/catalog/tax-codes/update", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "tax_code_management") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		_ = r.ParseForm()
		locale := httpx.ResolveLocale(w, r)
		id := strings.TrimSpace(r.Form.Get("id"))
		if id == "" {
			http.Error(w, "id required", http.StatusBadRequest)
			return
		}
		name, rateBP, takeawayBP, err := parseTaxCodeForm(r, locale)
		if err != nil {
			if se, ok := err.(httpStatusError); ok {
				http.Error(w, se.msg, se.status)
				return
			}
			// Genuinely unreachable -- see the identical comment on the create
			// handler above; parseTaxCodeForm never returns a bare error here
			// either. Routed through the localized helper defensively, with no
			// dedicated regression test for the same reason (ut-docs#945).
			common.LogAndLocalizedError(w, r, http.StatusBadRequest, "taxcodes.err.invalid_form", "taxcodes_update_form", err)
			return
		}
		if taxCodeRatesRefusedForCountry(d.CurrentState().Country, rateBP, takeawayBP) {
			http.Error(w, httpx.T(locale, "taxcodes.err.rate_not_de_fiscal"), http.StatusBadRequest)
			return
		}
		active := taxCodeFormActive(r)
		if err := updateTaxCodeCharged(r.Context(), d.Db, actorIDFor(r), id, name, rateBP, takeawayBP, active); err != nil {
			switch {
			case errors.Is(err, errTakeawayZero):
				http.Error(w, httpx.T(locale, "taxcodes.err.takeaway_zero"), http.StatusBadRequest)
			case errors.Is(err, data.ErrNameInvalidCharacters):
				http.Error(w, httpx.T(locale, "common.error.name_invalid_characters"), http.StatusBadRequest)
			case errors.Is(err, data.ErrTaxCodeNameExists):
				http.Error(w, httpx.T(locale, "taxcodes.err.duplicate_name"), http.StatusBadRequest)
			case errors.Is(err, data.ErrTaxCodeNotFound):
				http.Error(w, httpx.T(locale, "taxcodes.err.not_found"), http.StatusNotFound)
			default:
				common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "taxcodes.err.save_failed", "taxcodes_update_save", err)
			}
			return
		}
		renderTaxCodesTable(w, r)
	})

	// Saved and charged takeaway rate differ: use=saved charges the saved
	// rate from the next sale, use=charged writes the charged rate to the
	// code and changes no price.
	mux.HandleFunc("POST /api/catalog/tax-codes/takeaway-charge", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "tax_code_management") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		_ = r.ParseForm()
		locale := httpx.ResolveLocale(w, r)
		use := r.Form.Get("use")
		shownSaved, errSaved := strconv.Atoi(r.Form.Get("saved_bp"))
		shownCharged, errCharged := strconv.Atoi(r.Form.Get("charged_bp"))
		if (use != "saved" && use != "charged") || errSaved != nil || errCharged != nil {
			common.LocalizedError(w, r, http.StatusBadRequest, "taxcodes.err.invalid_form")
			return
		}
		err := settleTakeaway(r.Context(), d.Db, actorIDFor(r), strings.TrimSpace(r.Form.Get("id")), use == "saved", shownSaved, shownCharged,
			func(rateBP int, takeawayBP *int) bool {
				return taxCodeRatesRefusedForCountry(d.CurrentState().Country, rateBP, takeawayBP)
			})
		switch {
		case err == nil:
			renderTaxCodesTable(w, r)
		case errors.Is(err, data.ErrTaxCodeNotFound):
			http.Error(w, httpx.T(locale, "taxcodes.err.not_found"), http.StatusNotFound)
		case errors.Is(err, errTakeawayZero):
			http.Error(w, httpx.T(locale, "taxcodes.err.takeaway_zero"), http.StatusBadRequest)
		case errors.Is(err, errTakeawayMoved):
			http.Error(w, httpx.T(locale, "taxcodes.err.takeaway_moved"), http.StatusConflict)
		default:
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "taxcodes.err.save_failed", "taxcodes_takeaway_charge", err)
		}
	})
}
