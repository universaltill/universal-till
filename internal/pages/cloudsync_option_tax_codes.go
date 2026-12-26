package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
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
	changed, err := data.NewModifierRepo(d.Db).SetOptionTaxCodes(ctx, groupID, codes)
	if err != nil {
		return "", err
	}
	if len(changed) > 0 {
		auditCloudDirective(ctx, d, "modifier_group", groupID, "option_tax_codes_changed", map[string]any{"options": changed})
	}
	return fmt.Sprintf("tax codes of %d options set", len(in)), nil
}
