package pages

import (
	"context"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The receipt logo and its position from my.

func cloudSetReceiptLogo(ctx context.Context, _ *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	return shopSetupNotBuilt(cloudsync.TypeSetReceiptLogo)(ctx, p)
}

// remoteReceiptLogoReport is the check-in report of `receipt_logo`; nil until it is built.
func remoteReceiptLogoReport(context.Context, *common.Deps) any { return nil }
