package pages

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The tax code of items from my.: give one or many items a code, and the
// report of the shop's codes that my. offers for it.

// cloudActor is the audit actor of a change from my.
const cloudActor = "system"

// maxTaxCodeItems bounds one set_items_tax_code message.
const maxTaxCodeItems = 5000

func cloudSetItemsTaxCode(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	code, ok := p.Str("tax_code_id")
	if !ok || code == nil {
		return "", errors.New("bad tax_code_id")
	}
	raw, ok := p.Str("item_ids")
	var ids []string
	if !ok || raw == nil || json.Unmarshal([]byte(*raw), &ids) != nil || len(ids) == 0 || len(ids) > maxTaxCodeItems {
		return "", fmt.Errorf("item_ids must list 1 to %d items", maxTaxCodeItems)
	}
	repo := data.NewCatalogRepo(d.Db)
	res, err := repo.SetItemsTaxCode(ctx, *code, ids, func(tx *sql.Tx, res data.ItemsTaxCodeResult) error {
		rates, err := taxCodeRatesForAudit(ctx, tx, d, *code, res.Before)
		if err != nil {
			return err
		}
		return data.NewPOSRepo(d.Db).InsertAudit(ctx, tx, cloudActor, "tax_code", *code, "cloud_items_tax_code_set",
			map[string]any{"before": res.Before, "rates": rates, "same": res.Same, "missing": res.Missing}, time.Now().UTC().Format(time.RFC3339), "")
	})
	if err != nil {
		return "", err
	}
	msg := fmt.Sprintf("tax code set on %d item(s)", len(res.Before))
	if res.Same > 0 {
		msg += fmt.Sprintf("; %d already had it", res.Same)
	}
	if res.Missing > 0 {
		msg += fmt.Sprintf("; %d no longer exist", res.Missing)
	}
	return msg, nil
}

// auditRates are the rates of one code at the time of a change: a later edit
// of the code must not change what the audit row says.
type auditRates struct {
	Name       string `json:"name"`
	RateBP     int64  `json:"rate_bp"`
	TakeawayBP int64  `json:"takeaway_bp"` // charged on takeaway sales
}

// taxCodeRatesForAudit names the new code and every code an item had, by id;
// "" is no code, the shop's default rate.
func taxCodeRatesForAudit(ctx context.Context, tx *sql.Tx, d *common.Deps, to string, before map[string]string) (map[string]auditRates, error) {
	used := map[string]bool{to: true}
	for _, code := range before {
		used[code] = true
	}
	codes, err := data.NewCatalogRepo(d.Db).ListAllTaxCodesTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	sw, err := loadTakeawaySwitchTx(ctx, tx, d.Db)
	if err != nil {
		return nil, err
	}
	out := map[string]auditRates{}
	if used[""] {
		bp := int64(d.CurrentState().TaxRateBP)
		out[""] = auditRates{RateBP: bp, TakeawayBP: bp}
	}
	for _, c := range codes {
		if used[c.ID] {
			charged := effectiveRate(int(c.RateBP), sw.Charged(c.ID, int(c.RateBP)))
			out[c.ID] = auditRates{Name: c.Name, RateBP: c.RateBP, TakeawayBP: int64(charged)}
		}
	}
	return out, nil
}

// remoteTaxCode is one row of the check-in's tax_codes list. A nil rate means
// the dine-in rate, never 0 %.
type remoteTaxCode struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	RateBP int64  `json:"rate_bp"`
	// TakeawayRateBP is saved on the code, TakeawayChargedBP is charged; they
	// can differ (takeaway_charge.go).
	TakeawayRateBP    *int64 `json:"takeaway_rate_bp"`
	TakeawayChargedBP *int   `json:"takeaway_charged_bp"`
	// TakeawaySwitch: a plugin that switches rates is on. Without one,
	// takeaway sales are charged the dine-in rate.
	TakeawaySwitch bool `json:"takeaway_switch"`
	Active         bool `json:"active"`
	ItemCount      int  `json:"item_count"`
}

// remoteTaxCodesReport is the check-in report of `tax_codes`; nil on a read
// error, so the cloud keeps the list it has.
func remoteTaxCodesReport(ctx context.Context, d *common.Deps) any {
	repo := data.NewCatalogRepo(d.Db)
	codes, err := repo.ListAllTaxCodes(ctx)
	if err != nil {
		log.Printf("[cloudsync] tax codes report: %v", err)
		return nil
	}
	counts, err := repo.TaxCodeItemCounts(ctx)
	if err != nil {
		log.Printf("[cloudsync] tax codes report: %v", err)
		return nil
	}
	sw, err := loadTakeawaySwitch(ctx, d.Db)
	if err != nil {
		log.Printf("[cloudsync] tax codes report: %v", err)
		return nil
	}
	out := make([]remoteTaxCode, 0, len(codes))
	for _, c := range codes {
		out = append(out, remoteTaxCode{
			ID: c.ID, Name: c.Name, RateBP: c.RateBP, TakeawayRateBP: c.TakeawayRateBP,
			TakeawayChargedBP: sw.Charged(c.ID, int(c.RateBP)), TakeawaySwitch: sw.Active,
			Active: c.IsActive, ItemCount: counts[c.ID],
		})
	}
	return out
}
