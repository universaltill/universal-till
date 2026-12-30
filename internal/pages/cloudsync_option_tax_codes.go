package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// cloudSetOptionTaxCodes sets the tax codes of a modifier group's options from
// my.: {group_id, options}, options being a JSON array of {id, tax_code_id} in
// a string, tax_code_id "" = none. All or nothing; an option not named keeps
// its code. It is its own message, not a field of save_modifier_group, so that
// a till that does not know tax codes on options says so instead of saving
// the group and dropping the code. The switch (entitlement.OptionTaxCodes)
// does not apply: the owner set the code in my. on purpose.
func cloudSetOptionTaxCodes(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	groupID := p.ID("group_id")
	var in []struct {
		ID        string  `json:"id"`
		TaxCodeID *string `json:"tax_code_id"`
	}
	if err := json.Unmarshal([]byte(p.ID("options")), &in); groupID == "" || err != nil || len(in) == 0 {
		return "", errors.New("set_option_tax_codes needs group_id and options")
	}
	codes := make(map[string]string, len(in))
	for _, o := range in {
		if _, twice := codes[o.ID]; twice || o.ID == "" || o.TaxCodeID == nil {
			return "", errors.New("each option needs an id, once, and a tax_code_id")
		}
		codes[o.ID] = *o.TaxCodeID
	}
	repo := data.NewModifierRepo(d.Db)
	if err := optionTaxTillsReady(ctx, d, repo, codes, p.ID("unused_devices")); err != nil {
		return "", err
	}
	changed, err := repo.SetOptionTaxCodes(ctx, groupID, codes)
	if err != nil {
		return "", err
	}
	if len(changed) > 0 {
		auditCloudDirective(ctx, d, "modifier_group", groupID, "option_tax_codes_changed", map[string]any{"options": changed})
		reconcileOptionTaxTills(ctx, d)
	}
	return fmt.Sprintf("tax codes of %d options set", len(in)), nil
}

// optionTaxTillsReady refuses a new code while an additional till would still
// charge the item's own, and names it. unusedDevices is a JSON array of the
// device ids the owner confirmed in my. as no longer used; it counts only for a
// till that has been silent for long, and is remembered.
func optionTaxTillsReady(ctx context.Context, d *common.Deps, repo *data.ModifierRepo, codes map[string]string, unusedDevices string) error {
	fresh := false
	for id, code := range codes {
		if code == "" || fresh {
			continue
		}
		stored, err := repo.OptionTaxCode(ctx, id)
		fresh = err != nil || stored != code // an unknown option is refused below
	}
	if !fresh {
		return nil
	}
	var unused []string
	if unusedDevices != "" {
		if err := json.Unmarshal([]byte(unusedDevices), &unused); err != nil {
			return errors.New("unused_devices must be a list of device ids")
		}
	}
	tills, now := data.NewTillsRepo(d.Db), time.Now()
	list, err := tills.OptionTaxTills(ctx, now)
	if err != nil {
		return err
	}
	var names []string
	for _, t := range list {
		if t.Silent && t.DeviceID != "" && slices.Contains(unused, t.DeviceID) {
			if ok, err := tills.ConfirmTillUnused(ctx, t.ID, now); err != nil {
				return err
			} else if ok {
				auditCloudDirective(ctx, d, "till", t.ID, "till_unused_confirmed", nil)
				continue
			}
		}
		names = append(names, t.Name)
	}
	if len(names) > 0 {
		return fmt.Errorf("these tills need version %s or later before an option can have a tax code: %s. Update or remove them on the Tills page",
			data.OptionTaxMinTillVersion, strings.Join(names, ", "))
	}
	return nil
}

// optionTaxExamplesBudget is how long one check-in may ask the tax plugin for
// the examples; a question that has begun is finished.
const optionTaxExamplesBudget = 2 * time.Second

// optionTaxExampleMaxCodes bounds the report: every example lists the codes.
const optionTaxExampleMaxCodes = 30

// optionTaxExamples is each modifier group's example item with the rates it is
// charged without any option and with each active tax code (with_code), as the
// till's own engine and tax plugin work them out: my. shows with it which rate
// an option leads to before it is saved (ADR-0294 section 8). nil for a group without a priced item, while the tax
// plugin gives no answer, and for a shop without the switch.
func optionTaxExamples(ctx context.Context, d *common.Deps) map[string]any {
	if d.Engine == nil || !entitlement.OptionTaxCodes(ctx, data.NewSettingsRepo(d.Db)) {
		return nil
	}
	items, err := data.NewModifierRepo(d.Db).OptionTaxExampleItems(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: option tax examples failed: %v", err)
		return nil
	}
	codes, err := data.NewCatalogRepo(d.Db).ListAllTaxCodes(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: option tax examples failed: %v", err)
		return nil
	}
	out := make(map[string]any, len(items))
	start := time.Now()
	// The first active codes in the list's own order: which ones are left out
	// does not change from one check-in to the next.
	codes = slices.DeleteFunc(codes, func(c data.TaxCodeView) bool { return !c.IsActive })
	codes = codes[:min(len(codes), optionTaxExampleMaxCodes)]
	rates := func(bp pos.OptionTaxRates) map[string]any {
		m := map[string]any{"dine_in_bp": bp.DineInBP}
		if !httpx.OrderTypeOff() { // no key: every sale has the one rate
			m["takeaway_bp"] = bp.TakeawayBP
		}
		return m
	}
	for _, group := range slices.Sorted(maps.Keys(items)) { // one order: see the time limit
		it := items[group]
		// Answers are remembered, failures are not: a tax plugin that keeps
		// timing out must not hold up the check-in for every group. A group
		// left out has no example until the next one.
		if time.Since(start) > optionTaxExamplesBudget {
			break
		}
		if bp := d.Engine.OptionTaxExample(it, pos.TaxChoice{}); !bp.Blocked {
			// Asked with the item itself, as a sale would be. A code without an
			// answer is left out: my. then says that its rate is not known yet.
			with := make(map[string]any, len(codes))
			for _, c := range codes {
				if time.Since(start) > optionTaxExamplesBudget {
					break
				}
				if b := d.Engine.OptionTaxExample(it, pos.TaxChoice{Code: c.ID, RateBP: int(c.RateBP)}); !b.Blocked {
					with[c.ID] = rates(b)
				}
			}
			ex := rates(bp)
			ex["name"], ex["price_minor"], ex["with_code"] = it.Name, it.PriceMinor, with
			out[group] = ex
		}
	}
	return out
}
