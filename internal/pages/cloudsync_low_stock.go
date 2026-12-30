package pages

import (
	"context"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// maxReportedLowStock bounds the list; total counts every row.
const maxReportedLowStock = 200

type lowStockReportRow struct {
	ItemID       string  `json:"item_id"`
	Name         string  `json:"name"`
	Location     string  `json:"location"`
	Quantity     float64 `json:"quantity"`
	ReorderLevel int     `json:"reorder_level"`
}

type lowStockReport struct {
	Total int                 `json:"total"`
	Items []lowStockReportRow `json:"items"`
}

// remoteLowStockReport is the check-in report of `low_stock` (ut-docs#8963,
// #3389): the till's own low stock list, every location.
func remoteLowStockReport(ctx context.Context, d *common.Deps) any {
	rows, err := data.NewPOSRepo(d.Db).LowStockItemsFor(ctx, "", false)
	if err != nil {
		logging.L().Warnf("cloudsync: low stock report: %v", err)
		return nil
	}
	out := lowStockReport{Total: len(rows), Items: []lowStockReportRow{}}
	for _, r := range rows[:min(len(rows), maxReportedLowStock)] {
		out.Items = append(out.Items, lowStockReportRow{
			ItemID: r.ItemID, Name: r.Name, Location: r.LocationName, Quantity: float64(r.CurrentQty), ReorderLevel: r.ReorderLevel,
		})
	}
	return out
}
