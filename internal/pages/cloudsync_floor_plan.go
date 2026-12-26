package pages

import (
	"context"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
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

// reportedTable is one table of the check-in's `floor_plan` (ut-docs#3386):
// the drawing only. Its guest token (guest_tables) and whether an order is
// open on it are not part of it.
type reportedTable struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	AreaZone  string `json:"area_zone"`
	SeatCount int    `json:"seat_count"`
	Shape     string `json:"shape"`
	PosX      int    `json:"pos_x"`
	PosY      int    `json:"pos_y"`
	Enabled   bool   `json:"enabled"`
}

// remoteFloorPlanReport is the check-in report of `floor_plan`: every table,
// the ones turned off too, in the editor's order (area, then name). No table
// is an empty list. nil on a read error: the cloud keeps the plan it has.
func remoteFloorPlanReport(ctx context.Context, d *common.Deps) any {
	tables, err := data.NewPOSRepo(d.Db).ListTables(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: floor plan not reported this check-in: %v", err)
		return nil
	}
	out := make([]reportedTable, 0, len(tables))
	for _, t := range tables {
		out = append(out, reportedTable{ID: t.ID, Label: t.Label, AreaZone: t.AreaZone, SeatCount: t.SeatCount,
			Shape: t.Shape, PosX: t.PosX, PosY: t.PosY, Enabled: t.Enabled})
	}
	return out
}
