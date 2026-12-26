package pages

import (
	"context"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Tax codes from my.

func cloudSaveTaxCode(ctx context.Context, _ *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	return shopSetupNotBuilt(cloudsync.TypeSaveTaxCode)(ctx, p)
}

func cloudSetItemsTaxCode(ctx context.Context, _ *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	return shopSetupNotBuilt(cloudsync.TypeSetItemsTaxCode)(ctx, p)
}

// remoteTaxCodesReport is the check-in report of `tax_codes`; nil until it is built.
func remoteTaxCodesReport(context.Context, *common.Deps) any { return nil }
