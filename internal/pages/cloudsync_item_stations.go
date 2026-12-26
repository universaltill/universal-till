package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// A single item's kitchen stations from my. (ut-docs#8963): the same
// replace-all the till's catalogue page makes. Rows on the item win over its
// category's; no rows means the category decides.

// maxReportedItemStations bounds the item_stations report.
const maxReportedItemStations = 5000

func cloudSetItemStations(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	itemID := p.ID("item_id")
	var ids []string
	if err := json.Unmarshal([]byte(p.ID("station_ids")), &ids); err != nil || ids == nil {
		return "", errors.New("bad station_ids")
	}
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	item, ok, err := data.NewCatalogRepo(d.Db).GetItem(ctx, itemID)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", printerRefusal("item_not_found", "This item is no longer on the till.")
	}
	repo := data.NewPOSRepo(d.Db)
	stations, err := repo.ListKitchenStations(ctx)
	if err != nil {
		return "", err
	}
	want := map[string]bool{}
	for _, id := range ids {
		if _, ok := findKitchenStation(stations, id); !ok {
			return "", kitchenStationNotFound(id)
		}
		want[id] = true
	}
	msg := fmt.Sprintf("%s: %d kitchen stations", item.Name, len(want))
	now, err := repo.ItemStationRoutes(ctx, itemID)
	if err != nil {
		return "", err
	}
	same := len(now) == len(want)
	for _, id := range now {
		same = same && want[id]
	}
	if same {
		return msg, nil
	}
	if err := repo.SetItemStationRoutes(ctx, itemID, ids); err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "item", itemID, "item_station_routes_changed", map[string]any{"station_ids": ids})
	return msg, nil
}

type itemStations struct {
	ID         string   `json:"id"`
	StationIDs []string `json:"station_ids"`
}

// remoteItemStationsReport lists the items that have their own stations.
func remoteItemStationsReport(ctx context.Context, d *common.Deps) any {
	list, err := data.NewPOSRepo(d.Db).ListItemStationOverrides(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: item stations report: %v", err)
		return nil
	}
	if len(list) > maxReportedItemStations {
		// A cut list would show the rest as "as the category says".
		logging.L().Warnf("cloudsync: item stations report: %d items, over %d; not sent", len(list), maxReportedItemStations)
		return nil
	}
	out := make([]itemStations, 0, len(list))
	for _, o := range list {
		ids := append([]string{}, o.StationIDs...)
		slices.Sort(ids)
		out = append(out, itemStations{ID: o.ItemID, StationIDs: ids})
	}
	slices.SortFunc(out, func(a, b itemStations) int { return strings.Compare(a.ID, b.ID) })
	return out
}
