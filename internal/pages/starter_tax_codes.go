package pages

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/settings"
	"github.com/universaltill/universal-till/internal/taxrate"
)

// Starter tax codes follow the shop's country (ADR-0275). Migration 001
// seeds every till with the UK's rates; a German shop sold at 20 % VAT
// (2026-12-20 plugin test). Three entry points:
//
//   - setup (POST /api/setup): automatic, only on a till that has never sold;
//   - sample data (loadSampleData): the sample café code, same guard;
//   - Tax codes warning: an existing till already on the wrong rates is
//     told, and a manager applies the change with a confirm. Nothing on a
//     trading till changes by itself, and no past sale is touched (each sale
//     line stores its own rate).

// starterTaxRatesFor is the rates the starter codes should carry for a shop
// whose operator-confirmed standard rate is standardBP in country.
func starterTaxRatesFor(country string, standardBP int) data.StarterTaxRates {
	red, ok := data.BuiltinStarterReducedTaxRateBP(country)
	return data.StarterTaxRates{Country: country, StandardBP: standardBP, ReducedBP: red, HasReduced: ok}
}

// applyStarterTaxCodesAtSetup re-rates the untouched starter codes for the
// shop's country on a till that has never sold. Best effort: setup never
// fails on it (the Tax codes warning is the fallback).
func applyStarterTaxCodesAtSetup(ctx context.Context, db *sql.DB, st common.RuntimeState, reason string) {
	changed, err := data.NewCatalogRepo(db).ApplyStarterTaxCodes(ctx, starterTaxRatesFor(st.Country, st.TaxRateBP),
		data.StarterTaxApply{OnlyIfNoSales: true, Reason: reason})
	switch {
	case errors.Is(err, data.ErrStarterTaxCodesTillHasSales):
		logging.L().Infof("starter tax codes: the till has sales, not changed automatically (%s)", reason)
	case err != nil:
		logging.L().Errorf("starter tax codes (%s): %v", reason, err)
	case len(changed) > 0:
		logging.L().Infof("starter tax codes (%s): %d code(s) set to the rates of %s", reason, len(changed), st.Country)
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

// starterTaxMismatch lists what the warning shows: the planned changes,
// plus seeded codes the till cannot change by itself (NeedsReview).
func starterTaxMismatch(ctx context.Context, d *common.Deps) (rows []starterTaxMismatchRow, needsReview []data.StarterTaxCodeReview, sampleItems int, err error) {
	st := d.CurrentState()
	rates := starterTaxRatesFor(st.Country, st.TaxRateBP)
	repo := data.NewCatalogRepo(d.Db)
	plan, err := repo.PlanStarterTaxCodes(ctx, rates)
	if err != nil {
		return nil, nil, 0, err
	}
	for _, ch := range plan {
		rows = append(rows, starterTaxMismatchRow{
			Name:       ch.Name,
			From:       starterRateText(ch.FromBP, ch.FromTakeawayBP, ""),
			To:         starterRateText(ch.ToBP, ch.ToTakeawayBP, ""),
			Deactivate: ch.Deactivate,
		})
	}
	if needsReview, err = repo.StarterTaxCodeNeedsReview(ctx, rates); err != nil {
		return nil, nil, 0, err
	}
	sampleItems, err = repo.PlanStarterSampleItems(ctx, rates)
	return rows, needsReview, sampleItems, err
}

func starterRateText(bp int, takeaway *int, _ string) string {
	s := taxrate.FormatPercent(bp) + "%"
	if takeaway != nil {
		s += " / " + taxrate.FormatPercent(*takeaway) + "%"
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
		if _, err := data.NewCatalogRepo(d.Db).ApplyStarterTaxCodes(r.Context(), starterTaxRatesFor(st.Country, st.TaxRateBP),
			data.StarterTaxApply{ActorID: actor, Reason: "tax_codes_warning"}); err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "taxcodes.err.save_failed", "taxcodes_apply_starter_rates", err)
			return
		}
		w.Header().Set("HX-Refresh", "true")
		w.WriteHeader(http.StatusOK)
	})
}
