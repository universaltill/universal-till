package pages

import (
	"context"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Registers added, renamed and retired from my.

func cloudSaveRegister(ctx context.Context, _ *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	return shopSetupNotBuilt(cloudsync.TypeSaveRegister)(ctx, p)
}

func cloudRetireRegister(ctx context.Context, _ *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	return shopSetupNotBuilt(cloudsync.TypeRetireRegister)(ctx, p)
}
