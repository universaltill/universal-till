package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The tax code of items from my.: give one or many items a code, and the
// report of the shop's codes that my. offers for it.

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
	set, missing, err := data.NewCatalogRepo(d.Db).SetItemsTaxCode(ctx, *code, ids)
	if err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "tax_code", *code, "cloud_items_tax_code_set", map[string]any{"item_ids": ids, "set": set, "missing": missing})
	msg := fmt.Sprintf("tax code set on %d item(s)", set)
	if missing > 0 {
		msg += fmt.Sprintf("; %d no longer exist", missing)
	}
	return msg, nil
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
