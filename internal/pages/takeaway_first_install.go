package pages

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/diagnostics"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/taxrate"
)

// takenRate is one tax code whose saved takeaway rate a first install took.
type takenRate struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	RateBP     int    `json:"rate_bp"`
	TakeawayBP int    `json:"takeaway_bp"`
}

// takeSavedRatesOnFirstInstall runs after every install of a plugin. The
// first install of the rate switch in a shop is the consent to charge the
// takeaway rates already saved on the tax codes (product decision of
// 2026-09-01, ut-docs#1370), and takeawayTakenNotice shows them. Any other
// activation moves nothing: an update, a rollback, switching the plugin on
// again and a reinstall leave the charged rates alone, and the Tax codes
// screen shows where the two differ (owner, 2026-12-26). An additional till
// takes nothing either: the main till's settings reach it by sync.
// Best-effort: the install has succeeded, so a failure is logged.
func takeSavedRatesOnFirstInstall(ctx context.Context, d *common.Deps, pluginID string) {
	if d.SyncPrimaryURL(ctx) != "" {
		return
	}
	var taken []takenRate
	err := withTakeawayTx(ctx, d.Db, func(tx *sql.Tx) (bool, error) {
		owner, _, found, err := takeawayRateOwnerTx(ctx, tx, d.Db)
		if err != nil || !found || owner != pluginID {
			return false, err
		}
		repo := data.NewPluginRepo(d.Db)
		first, err := repo.FirstInstall(ctx, tx, pluginID)
		if err != nil || !first {
			return false, err
		}
		now, err := repo.JSONMapSettingTx(ctx, tx, pluginID, takeawayOverrides)
		if err != nil || len(now) > 0 {
			return false, err // rates of an earlier install survived it
		}
		codes, err := data.NewCatalogRepo(d.Db).ListAllTaxCodesTx(ctx, tx)
		if err != nil {
			return false, err
		}
		for _, c := range codes {
			// > 0: the plugin reads 0 or less as "no rate" (ut-docs#1351).
			if c.TakeawayRateBP == nil || *c.TakeawayRateBP <= 0 || *c.TakeawayRateBP == c.RateBP {
				continue
			}
			bp := int(*c.TakeawayRateBP)
			if _, err := chargeTakeawayTx(ctx, tx, d.Db, "system", c.ID, &bp); err != nil {
				return false, err
			}
			taken = append(taken, takenRate{ID: c.ID, Name: c.Name, RateBP: int(c.RateBP), TakeawayBP: bp})
		}
		return len(taken) > 0, repo.InsertAudit(ctx, tx, data.AuditTakeawayRatesTaken, pluginID, map[string]any{"rates": taken}, time.Now().UTC())
	})
	if err != nil {
		log.Printf("[tax] take the saved takeaway rates on the install of %s: %v", pluginID, err)
		return
	}
	if diagnostics.Active() {
		for _, t := range taken {
			diagnostics.Emit(diagnostics.TaxProvenance{TaxCodeID: t.ID, From: diagnostics.ProvenanceCatalogSuggestion, To: diagnostics.ProvenanceActiveOverride})
		}
	}
}

// takeawayTakenFor is how long the notice of a first install stays.
const takeawayTakenFor = 30 * 24 * time.Hour

type takeawayTakenView struct {
	Date  string
	Codes []takeawayTakenCode
}

type takeawayTakenCode struct{ Name, Rate, Takeaway string }

// takeawayTakenNotice is what the tax plugin's first install started to
// charge, for the plugins page and the Tax codes page; nil = nothing to show.
func takeawayTakenNotice(d *common.Deps, r *http.Request) *takeawayTakenView {
	ctx := r.Context()
	owner, active, _, err := takeawayRateOwner(ctx, d.Db)
	if err != nil || !active {
		return nil
	}
	raw, at, found, err := data.NewPluginRepo(d.Db).LastPluginAudit(ctx, owner, data.AuditTakeawayRatesTaken)
	if err != nil {
		log.Printf("[tax] read the rates the install took: %v", err)
	}
	if err != nil || !found || time.Since(at) > takeawayTakenFor {
		return nil
	}
	var p struct {
		Rates []takenRate `json:"rates"`
	}
	if err := json.Unmarshal([]byte(raw), &p); err != nil || len(p.Rates) == 0 {
		return nil
	}
	loc := httpx.RequestLocale(r)
	pct := func(bp int) string { return httpx.FormatPercentDisplay(taxrate.FormatPercent(bp), loc) }
	v := &takeawayTakenView{Date: at.In(time.Local).Format("2006-01-02")}
	for _, c := range p.Rates {
		v.Codes = append(v.Codes, takeawayTakenCode{Name: c.Name, Rate: pct(c.RateBP), Takeaway: pct(c.TakeawayBP)})
	}
	return v
}

// chargeNewTaxCodes charges the takeaway rates of codes made just now (sample
// data): every code whose id is not in known. The shop's own codes are never
// touched.
func chargeNewTaxCodes(ctx context.Context, db *sql.DB, known map[string]bool) {
	_, _, found, err := takeawayRateOwner(ctx, db)
	if err != nil || !found {
		if err != nil {
			log.Printf("[tax] resolve the rate switch: %v", err)
		}
		return
	}
	codes, err := data.NewCatalogRepo(db).ListAllTaxCodes(ctx)
	if err != nil {
		log.Printf("[tax] list tax codes: %v", err)
		return
	}
	made := map[string]int{}
	for _, c := range codes {
		if !known[c.ID] && c.TakeawayRateBP != nil && *c.TakeawayRateBP > 0 {
			made[c.ID] = int(*c.TakeawayRateBP)
		}
	}
	if len(made) > 0 {
		mergeTakeawayOverrides(ctx, db, made)
	}
}

// taxCodeIDs is the set of the shop's tax codes, for chargeNewTaxCodes.
func taxCodeIDs(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	codes, err := data.NewCatalogRepo(db).ListAllTaxCodes(ctx)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]bool, len(codes))
	for _, c := range codes {
		ids[c.ID] = true
	}
	return ids, nil
}
