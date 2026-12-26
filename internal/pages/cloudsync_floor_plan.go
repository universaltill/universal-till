package pages

import (
	"context"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Tables and the floor plan from my.

func cloudSaveTable(ctx context.Context, _ *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	return shopSetupNotBuilt(cloudsync.TypeSaveTable)(ctx, p)
}

func cloudSetTableEnabled(ctx context.Context, _ *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	return shopSetupNotBuilt(cloudsync.TypeSetTableEnabled)(ctx, p)
}

func cloudSetFloorPlan(ctx context.Context, _ *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	return shopSetupNotBuilt(cloudsync.TypeSetFloorPlan)(ctx, p)
}

// remoteFloorPlanReport is the check-in report of `floor_plan`; nil until it is built.
func remoteFloorPlanReport(context.Context, *common.Deps) any { return nil }
