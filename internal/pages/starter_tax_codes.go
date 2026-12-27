package pages

import (
	"context"
	"database/sql"
	"log"
	"net/http"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/settings"
	"github.com/universaltill/universal-till/internal/taxrate"
)

// Starter tax codes follow the shop's country (ADR-0275). Migration 001
// seeds every till with the UK's rates; a German shop sold at 20 % VAT
// (2026-12-20 plugin test). Three entry points:
//
//   - setup (POST /api/setup): automatic; the till's own starter codes only
//     on a till that has never sold;
//   - sample data (loadSampleData): the same pass; the sample café code and
//     the sample items' links follow the country even on a till that has
//     sold (they are sample data, review S5);
//   - Tax codes warning: an existing till already on the wrong rates is
//     told, and a manager applies the change with a confirm. Nothing on a
//     trading till changes by itself, and no past sale is touched (each sale
//     line stores its own rate).
//
// Every pass that re-rates a code with a takeaway rate also moves the tax
// plugin's takeaway override entry for it, while that entry still holds the
// old rate (followStarterTakeawayOverrides, review S1).

// starterTaxRatesFor is the rates the starter codes should carry for a shop
// whose operator-confirmed standard rate is standardBP in country. The
// standard rate is applied only when it is the country's built-in one, and
// every target rate must pass the same fiscal rate-set check as a manual
// tax-code save (ADR-0136 Decision 8, review S3).
func starterTaxRatesFor(country string, standardBP int) data.StarterTaxRates {
	red, ok := data.BuiltinStarterReducedTaxRateBP(country)
	std, hasStd := data.BuiltinStandardTaxRateBP(country)
	return data.StarterTaxRates{
		Country: country, StandardBP: standardBP,
		CountryStandardBP: std, HasCountryStandard: hasStd,
		ReducedBP: red, HasReduced: ok,
		RateAllowed: func(bp int) bool { return !taxCodeRatesRefusedForCountry(country, bp, nil) },
	}
}

// applyStarterTaxCodesAtSetup re-rates the untouched starter codes for the
// shop's country (the till's own ones only on a till that has never sold).
// Best effort: setup never fails on it (the Tax codes warning is the
// fallback).
func applyStarterTaxCodesAtSetup(ctx context.Context, db *sql.DB, st common.RuntimeState, reason string) {
	changed, err := data.NewCatalogRepo(db).ApplyStarterTaxCodes(ctx, starterTaxRatesFor(st.Country, st.TaxRateBP),
		data.StarterTaxApply{OnlyIfNoSales: true, Reason: reason})
	if err != nil {
		logging.L().Errorf("starter tax codes (%s): %v", reason, err)
		return
	}
	if len(changed) > 0 {
		logging.L().Infof("starter tax codes (%s): %d code(s) set to the rates of %s", reason, len(changed), st.Country)
	}
	followStarterTakeawayOverrides(ctx, db, changed)
}

// followStarterTakeawayOverrides moves the rate-switch owner's
// takeaway_rate_overrides entry (ADR-0129 §2; the owner is found by its
// tax.rate.ask hook, never by id or country) for each re-rated code whose
// takeaway rate changed, while the entry still holds the old rate; a
// manager's own value is kept. The add-only reconcile never replaces an
// entry, so without this the plugin kept charging the UK's 5 % takeaway
// (review S1). The repo bumps the bus generation after a write, so cached
// tax answers are asked again. Best effort: logs, never fails the caller.
func followStarterTakeawayOverrides(ctx context.Context, db *sql.DB, changed []data.StarterTaxCodeChange) {
	entries := map[string]data.JSONMapReplace{}
	for _, ch := range changed {
		if ch.FromTakeawayBP == nil || ch.Deactivate {
			continue
		}
		if ch.ToTakeawayBP != nil && *ch.ToTakeawayBP == *ch.FromTakeawayBP {
			continue
		}
		to := ch.ToTakeawayBP
		if to != nil && *to <= 0 {
			to = nil // the plugin treats <= 0 as "no opinion" (ut-docs#1351)
		}
		entries[ch.ID] = data.JSONMapReplace{From: *ch.FromTakeawayBP, To: to}
	}
	if len(entries) == 0 {
		return
	}
	ownerID, _, found, err := takeawayRateOwner(ctx, db)
	if err != nil {
		log.Printf("[plugins] resolve the %s owner for the starter takeaway overrides: %v", taxRateAskEvent, err)
		return
	}
	if !found {
		return
	}
	repo := data.NewPluginRepo(db).OnSettingsChanged(func() { plugins.SharedBus(db).BumpGeneration() })
	if _, err := repo.ReplaceJSONMapSettingEntries(ctx, ownerID, "takeaway_rate_overrides", entries); err != nil {
		log.Printf("[plugins] starter takeaway overrides for %s: %v", ownerID, err)
	}
}

// starterTaxRatesFromSettings reads the shop's country and standard rate
// straight from the settings store, for callers that hold only the DB
// (loadSampleData). ok=false when no standard rate was ever saved: setup
// has not run, so there is nothing to follow yet.
func starterTaxRatesFromSettings(ctx context.Context, db *sql.DB) (country string, rates data.StarterTaxRates, ok bool) {
	store := settings.NewStore(db)
	rate, found, err := store.Get(ctx, common.KeyTaxRate)
	if err != nil || !found {
		return "", data.StarterTaxRates{}, false
	}
	bp, valid := taxrate.ParsePercent(rate)
	if !valid {
		return "", data.StarterTaxRates{}, false
	}
	country, _, _ = store.Get(ctx, common.KeyCountry)
	return country, starterTaxRatesFor(country, bp), true
}

// starterTaxMismatchRow is one line of the Tax codes warning.
type starterTaxMismatchRow struct {
	Name, From, To string
	Deactivate     bool
}

// starterTaxReviewRow is one "check this code" line of the warning.
type starterTaxReviewRow struct {
	ID, Name, Rate string
	InUse          bool
}

// starterTaxMismatch lists what the warning shows: the planned changes,
// the seeded codes the till does not change by itself (review), how many
// sample items would move, and the ones the shop renamed, which do not. Plain reads only (review S2).
func starterTaxMismatch(ctx context.Context, d *common.Deps, locale string) (rows []starterTaxMismatchRow, review []starterTaxReviewRow, sampleItems int, renamed []string, err error) {
	st := d.CurrentState()
	rates := starterTaxRatesFor(st.Country, st.TaxRateBP)
	repo := data.NewCatalogRepo(d.Db)
	plan, err := repo.PlanStarterTaxCodes(ctx, rates)
	if err != nil {
		return nil, nil, 0, nil, err
	}
	for _, ch := range plan {
		rows = append(rows, starterTaxMismatchRow{
			Name:       ch.Name,
			From:       starterRateText(ch.FromBP, ch.FromTakeawayBP, locale),
			To:         starterRateText(ch.ToBP, ch.ToTakeawayBP, locale),
			Deactivate: ch.Deactivate,
		})
	}
	needsReview, err := repo.StarterTaxCodeNeedsReview(ctx, rates)
	if err != nil {
		return nil, nil, 0, nil, err
	}
	for _, rv := range needsReview {
		review = append(review, starterTaxReviewRow{ID: rv.ID, Name: rv.Name, Rate: starterRateText(rv.RateBP, rv.TakeawayBP, locale), InUse: rv.InUse})
	}
	if sampleItems, err = repo.PlanStarterSampleItems(ctx, rates); err != nil {
		return nil, nil, 0, nil, err
	}
	renamed, err = repo.RenamedStarterSampleItems(ctx, rates)
	return rows, review, sampleItems, renamed, err
}

// starterRateText formats a rate (and takeaway rate) like the Tax codes
// table does: the locale's separator, percent sign and digits.
func starterRateText(bp int, takeaway *int, locale string) string {
	s := httpx.FormatPercentDisplay(taxrate.FormatPercent(bp), locale)
	if takeaway != nil {
		s += " / " + httpx.FormatPercentDisplay(taxrate.FormatPercent(*takeaway), locale)
	}
	return s
}

// registerStarterTaxCodes adds POST /api/catalog/tax-codes/apply-starter-rates:
// the manager's confirmed action from the Tax codes warning.
func registerStarterTaxCodes(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("POST /api/catalog/tax-codes/apply-starter-rates", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "tax_code_management") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		st := d.CurrentState()
		actor := ""
		if u, ok := auth.FromContext(r.Context()); ok {
			actor = u.ID
		}
		changed, err := data.NewCatalogRepo(d.Db).ApplyStarterTaxCodes(r.Context(), starterTaxRatesFor(st.Country, st.TaxRateBP),
			data.StarterTaxApply{ActorID: actor, Reason: "tax_codes_warning"})
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "taxcodes.err.save_failed", "taxcodes_apply_starter_rates", err)
			return
		}
		followStarterTakeawayOverrides(r.Context(), d.Db, changed)
		w.Header().Set("HX-Refresh", "true")
		w.WriteHeader(http.StatusOK)
	})
}
