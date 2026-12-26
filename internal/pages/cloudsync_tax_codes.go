package pages

import (
	"context"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// A tax code saved from my. (the items' codes: cloudsync_item_tax_code.go).

func cloudSaveTaxCode(ctx context.Context, _ *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	return shopSetupNotBuilt(cloudsync.TypeSaveTaxCode)(ctx, p)
}
