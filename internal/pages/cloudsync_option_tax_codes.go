package pages

import (
	"context"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The tax code of a modifier option from my. (set_option_tax_codes).

func cloudSetOptionTaxCodes(ctx context.Context, _ *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	return shopSetupNotBuilt(cloudsync.TypeSetOptionTaxCodes)(ctx, p)
}
