package pages

import (
	"context"
	"encoding/json"
	"html/template"
	"math"
	"net/http"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pages/itemsnav"
	"github.com/universaltill/universal-till/internal/pos"
)

// stockRow is one rendered row of the /inventory stock-levels table.
type stockRow struct {
	data.LowStockItem
	Low      bool
	DaysLeft int  // predicted days of stock left; -1 = no sell rate
	RunsOut  bool // predicted stockout within the warning window
	OrderQty int  // suggested order to reach coverDays of stock; 0 = none
}

// inventoryCategoryNode is one data.CategoryNode as /inventory's
// category-filter chip row's client-side JS needs it (ut-docs#2119):
// id/name/parentId only. See catalog/handlers.go's categoryFilterNodeJSON
// (same shape, same reason) — kept as its own small copy here rather than
// a cross-package export since both packages need only these three fields
// and the type is otherwise unused outside its own file.
type inventoryCategoryNode struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	ParentID string `json:"parentId"`
}

// inventoryCategoryNodesJSON serializes the full flat category list (the
// same slice CategoryFilterOptions renders chips from) for
// category-filter.js's expand() tree walk to consume client-side.
func inventoryCategoryNodesJSON(nodes []data.CategoryNode) template.JS {
	out := make([]inventoryCategoryNode, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, inventoryCategoryNode{ID: n.ID, Name: n.Name, ParentID: n.ParentID})
	}
	b, err := json.Marshal(out)
	if err != nil {
		return template.JS("[]")
	}
	return template.JS(b)
}

// stockLevelsForDisplay computes the /inventory table's rows and the
// running-out count — shared by the full page render and the
// stock-updated-triggered partial refresh (registerInventoryPage's
// /ui/inventory/stock-table), so both use identical logic. ut-docs#3631:
// every active, stock-tracked item is listed (an item never received shows
// qty 0 at Main), since tapping a row is now the only way into the
// receive/adjust dialog.
func stockLevelsForDisplay(ctx context.Context, d *common.Deps) ([]stockRow, int) {
	posRepo := data.NewPOSRepo(d.Db)
	rawLevels, _ := posRepo.ListStockLevelsIncludingUnstocked(ctx)
	// Sell-rate prediction (28-day average): "this item runs out in ~N
	// days at the current rate". Best-effort — no history, no column. The
	// +1s pad keeps a sale committed in this SAME wall-clock second inside
	// the window: SQL comparisons truncate to whole seconds, so an
	// exact-now exclusive upper bound can otherwise drop it (see
	// reportNow's doc comment in reports_page.go). ut-docs#4134: a shop
	// that sells without tracking stock gets no prediction at all — with
	// no rates every row keeps DaysLeft -1, RunsOut false and OrderQty 0,
	// while its quantity and reorder-level Low flag stay listed.
	var rates, variantRates map[string]float64
	if !d.CurrentState().AllowNegativeInventory {
		sellRateNow := time.Now().Add(time.Second)
		rates, _ = posRepo.ItemDirectDailySellRates(ctx, sellRateNow.Add(-28*24*time.Hour), sellRateNow)
		variantRates, _ = posRepo.VariantDailySellRates(ctx, sellRateNow.Add(-28*24*time.Hour), sellRateNow)
	}

	// coverBufferDays is the safety-stock buffer added on top of the
	// effective warn window (LowStockItem.EffectiveWarnDays — the item's
	// own lead time once set) to get the reorder-suggestion target — with
	// no lead time set this reproduces today's exact 7+7=14-day default.
	const coverBufferDays = 7
	runningOut := 0
	levels := make([]stockRow, 0, len(rawLevels))
	for _, l := range rawLevels {
		row := stockRow{
			LowStockItem: l,
			Low:          l.ReorderLevel > 0 && l.CurrentQty < float64(l.ReorderLevel),
			DaysLeft:     -1,
		}
		effectiveWarnDays := l.EffectiveWarnDays()
		effectiveCoverDays := effectiveWarnDays + coverBufferDays
		rate := l.SellRate(rates, variantRates)
		if rate > 0 && l.CurrentQty > 0 {
			row.DaysLeft = l.DaysLeftAt(rate)
		} else if rate > 0 && l.CurrentQty <= 0 {
			row.DaysLeft = 0
		}
		row.RunsOut = l.IsRunningOut(rate)
		if row.RunsOut && rate > 0 {
			if need := rate*float64(effectiveCoverDays) - l.CurrentQty; need > 0 {
				row.OrderQty = int(math.Ceil(need))
			}
		}
		if row.RunsOut {
			runningOut++
		}
		levels = append(levels, row)
	}
	return levels, runningOut
}

func registerInventoryPage(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("/inventory", func(w http.ResponseWriter, r *http.Request) {
		// ut-docs#3079: stock is a manager surface (migration 052).
		if !requirePage(d, w, r, "stock_management") {
			return
		}
		ctx := r.Context()
		catRepo := data.NewCatalogRepo(d.Db)

		levels, runningOut := stockLevelsForDisplay(ctx, d)
		locations, _ := data.NewPOSRepo(d.Db).ListActiveStockLocations(ctx)
		items, _ := catRepo.ListItems(ctx)

		// Compact id/name/sku list for the item picker.
		type pickerItem struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			SKU  string `json:"sku"`
		}
		// ut-docs#2119: deliberately NOT via the item-edit unfiltered
		// lookup catRepo already backs elsewhere on this page (there isn't
		// one here today) — same reasoning as catalog/handlers.go's own
		// CategoryFilterOptions: a deactivated category has no items a
		// shop owner should be able to filter INTO.
		categoryFilterOptions, err := catRepo.ListActiveCategories(ctx)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "catalog.error.server", err)
			return
		}
		// ut-docs#2140: a still-active child whose parent was deactivated
		// (and so is missing from the slice above) would otherwise get no
		// chip at all — see TopLevelForFilterChips' own doc comment.
		categoryFilterOptions = data.TopLevelForFilterChips(categoryFilterOptions)

		picker := make([]pickerItem, 0, len(items))
		for _, it := range items {
			// ut-docs#1850: an item flagged stock_untracked never carries an
			// inventory row, so offering it in the goods-in/adjustment
			// picker would let a manager record a movement (and thereby
			// create the very row this flag exists to prevent).
			if it.StockUntracked {
				continue
			}
			picker = append(picker, pickerItem{ID: it.ID, Name: it.Name, SKU: it.SKU})
		}
		pickerJSON, _ := json.Marshal(picker)

		// ut-docs#5852: the stock-take starts at the till's register location
		// (else Main). Counting is a main-till job: a replica's stock is
		// re-pulled from the main till, so it hides the button.
		stockTakeLoc, _ := pos.ResolveStockLocationID(ctx, d.Db, tillRegisterIDBestEffort(ctx, d))
		syncPrimary := d.SyncPrimaryURL(ctx)

		data := map[string]any{
			"StockTakeDefaultLocation": stockTakeLoc,
			"IsReplica":                syncPrimary != "",
			"title":                    httpx.T(httpx.RequestLocale(r), "page.title.inventory"),
			"theme":                    d.ResolvedTheme(r),
			"menuItems":                d.MenuSnapshot(),
			"StockLevels":              levels,
			"RunningOut":               runningOut,
			"Locations":                locations,
			"ItemsJSON":                template.JS(pickerJSON),
			"SyncPrimary":              syncPrimary,
			"SyncUnreachable":          d.MainTillUnreachable != nil && d.MainTillUnreachable(r.Context()),
			"CategoryFilterOptions":    categoryFilterOptions,
			"CategoryNodesJSON":        inventoryCategoryNodesJSON(categoryFilterOptions),
		}
		// ut-docs#1950: /inventory is one of the /items rail's five section
		// destinations — an htmx request from that panel (NOT a stale history
		// restore, see httpx.IsFragmentSwap) gets just the "content" block
		// plus an out-of-band refresh of the rail so its is-current highlight
		// follows the click; a plain browser GET (deep link) still gets the
		// exact same full standalone page as before this card.
		if httpx.IsFragmentSwap(w, r) {
			httpx.RenderContentFragment("ui/pages/inventory.html", data)(w, r)
			itemsnav.WriteRailOOB(w, r, httpx.FuncsFor(httpx.RequestLocale(r)), "/inventory", itemsnav.ResolveRail(httpx.RequestLocale(r), d.ItemsAmendmentsSnapshot(), d.ItemsDemoted(r.Context())))
			return
		}
		httpx.Render("ui/pages/inventory.html", data)(w, r)
	})

	// Stock-levels table, on its own so it can be refreshed in place after a
	// receive/adjust (see writeHTMLStockChanged's
	// HX-Trigger: stock-updated, which the table in inventory.html listens
	// for) without a full page reload.
	mux.HandleFunc("/ui/inventory/stock-table", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "stock_management") { // ut-docs#3079
			return
		}
		levels, runningOut := stockLevelsForDisplay(r.Context(), d)
		httpx.RenderPartial("ui/partials/stock_table.html", map[string]any{
			"StockLevels": levels,
			"RunningOut":  runningOut,
		})(w, r)
	})
}
