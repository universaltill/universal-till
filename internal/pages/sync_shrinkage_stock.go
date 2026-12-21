package pages

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
)

// LAN sync D3 for comp/waste stock (owner 2026-12-20): a comp or waste on a
// joined till takes the item out of the shop's stock, which the main till
// owns. Like a sale's stock decrement it travels in the joined till's push
// tick; the main till applies it once per removal event id, at the stock
// location of the reporting till's register (as applyJournal does for a
// sale), never refused on stock. Only the stock effect travels: each till's
// shrinkage_events stay its own history. Wire rules as /api/sync/no-sales.

// journalShrinkageStock is one comp/waste stock removal on the wire. No
// till_id: the main till takes the till from the authenticated bearer.
type journalShrinkageStock struct {
	ID         string  `json:"id"`
	CreatedAt  string  `json:"created_at"`
	Reason     string  `json:"reason"`
	ItemID     string  `json:"item_id,omitempty"`
	VariantID  string  `json:"variant_id,omitempty"`
	Quantity   float64 `json:"quantity"`
	RegisterID string  `json:"register_id"`
	ActorID    string  `json:"actor_id"`
}

const (
	// shrinkageStockJournalMaxBatch caps one POST body, the /api/sync/sales limit.
	shrinkageStockJournalMaxBatch = 100
	// shrinkageStockPushBatch is how many removals one push tick sends.
	shrinkageStockPushBatch = 50
	// shrinkageStockMaxIDBytes bounds the id-like fields (a "remove:" + uuid id fits).
	shrinkageStockMaxIDBytes = 80
	// shrinkageStockMaxQty bounds one removal's quantity (external input).
	shrinkageStockMaxQty = 1e6
	// shrinkageStockPushCursorKey holds the joined till's "<created_at>|<id>" cursor.
	shrinkageStockPushCursorKey = "sync.shrinkage_stock_push_cursor"
)

// invalidJournalShrinkageStock names what is wrong with a journaled removal
// ("" when valid). External input: every field is bounded before use.
func invalidJournalShrinkageStock(j journalShrinkageStock) string {
	var bad []string
	if j.ID == "" || len(j.ID) > shrinkageStockMaxIDBytes {
		bad = append(bad, "id")
	}
	if _, err := time.Parse(time.RFC3339, j.CreatedAt); err != nil {
		bad = append(bad, "created_at")
	}
	if j.Reason != "comp" && j.Reason != "waste" {
		bad = append(bad, "reason")
	}
	if (j.ItemID == "") == (j.VariantID == "") || len(j.ItemID) > shrinkageStockMaxIDBytes || len(j.VariantID) > shrinkageStockMaxIDBytes {
		bad = append(bad, "item_id/variant_id")
	}
	if !(j.Quantity > 0) || j.Quantity > shrinkageStockMaxQty || math.IsInf(j.Quantity, 0) {
		bad = append(bad, "quantity")
	}
	if len(j.RegisterID) > shrinkageStockMaxIDBytes {
		bad = append(bad, "register_id")
	}
	if len(j.ActorID) > shrinkageStockMaxIDBytes {
		bad = append(bad, "actor_id")
	}
	return strings.Join(bad, ", ")
}

// registerSyncShrinkageStock mounts the main-till side. An invalid entry, or
// one naming an item this till does not have (a foreign-key refusal, which
// would recur on every retry), is skipped and counted as rejected; any other
// DB error rejects the batch (422) so the joined till retries it next tick.
func registerSyncShrinkageStock(mux *http.ServeMux, d *common.Deps) {
	tills := data.NewTillsRepo(d.Db)
	posRepo := data.NewPOSRepo(d.Db)

	mux.HandleFunc("POST /api/sync/shrinkage-stock", func(w http.ResponseWriter, r *http.Request) {
		till, ok := syncTill(w, r, tills)
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "error": "unauthorized"})
			return
		}
		if refuseIfReplaced(w, r, d) {
			return
		}
		var batch []journalShrinkageStock
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil || len(batch) > shrinkageStockJournalMaxBatch {
			common.LocalizedError(w, r, http.StatusBadRequest, "sync.error.bad_batch")
			return
		}
		applied, skipped, rejected := 0, 0, 0
		for _, j := range batch {
			if bad := invalidJournalShrinkageStock(j); bad != "" {
				logging.L().Warnf("shrinkage stock journal entry %q from till %s (%s) rejected: invalid %s — skipping",
					j.ID, till.Name, till.ID, bad)
				rejected++
				continue
			}
			locID, err := pos.ResolveStockLocationID(r.Context(), d.Db, j.RegisterID)
			if err != nil {
				logging.L().Errorf("sync shrinkage stock %s from %s: location: %v", j.ID, till.Name, err)
				common.LocalizedError(w, r, http.StatusUnprocessableEntity, "sync.error.apply_failed")
				return
			}
			ok, moved, err := posRepo.ApplyJournaledShrinkageStock(r.Context(), data.ShrinkageStockJournal{
				EventID: j.ID, CreatedAt: j.CreatedAt, Reason: j.Reason, ItemID: j.ItemID, VariantID: j.VariantID,
				Quantity: j.Quantity, RegisterID: j.RegisterID, ActorID: j.ActorID,
			}, locID)
			switch {
			case err != nil && isForeignKeyViolation(err):
				logging.L().Warnf("shrinkage stock journal entry %q from till %s (%s) rejected: %s — skipping",
					j.ID, till.Name, till.ID, foreignKeyViolationReason(err))
				rejected++
			case err != nil:
				logging.L().Errorf("sync shrinkage stock apply %s from %s: %v", j.ID, till.Name, err)
				common.LocalizedError(w, r, http.StatusUnprocessableEntity, "sync.error.apply_failed")
				return
			case ok:
				applied++
				afterShrinkageStockMove(r.Context(), d, j.Reason, j.ItemID, j.VariantID, j.ItemID+j.VariantID, locID, moved,
					"journaled "+j.Reason+" from till "+till.ID)
			default:
				skipped++
			}
		}
		if applied > 0 {
			// Another till's removal moved the shop-wide stock (ADR-0114 §2), as for journaled sales.
			d.NudgeLink(fleetlink.ScopeStock)
		}
		if applied > 0 || rejected > 0 {
			_ = posRepo.InsertAudit(r.Context(), nil, "system", "till", till.ID, "shrinkage_stock_synced",
				map[string]any{"applied": applied, "skipped": skipped, "rejected": rejected},
				time.Now().UTC().Format(time.RFC3339), "")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]int{"applied": applied, "skipped": skipped, "rejected": rejected}, "error": nil,
		})
	})
}

// afterShrinkageStockMove sends what a sale's stock movement sends after its
// commit, for a comp/waste removal that touched tracked stock: stock.adjusted
// for inventory connectors, a Problem when the shop's no-negative-stock rule
// clamped it (the Shrinkage & Loss report keeps the full quantity, the stock
// ledger does not), and a Problem when it took the level below zero (as
// warnIfStockNegative does for a sale; only on the till that owns stock, the
// caller decides). name labels the item in those Problems.
func afterShrinkageStockMove(ctx context.Context, d *common.Deps, reason, itemID, variantID, name, locationID string,
	mv data.ShrinkageStockMove, source string) {
	if !mv.Tracked {
		return
	}
	publishShrinkageStockAdjusted(ctx, d, reason, itemID, variantID, locationID, mv.Moved)
	if mv.Moved < mv.Requested {
		logging.L().Warnf("%s: not enough stock of %q to take %.2f out (location %s), took %.2f; the shop does not allow negative stock",
			source, name, mv.Requested, locationID, mv.Moved)
	}
	if mv.OnHandBefore >= 0 && mv.OnHandBefore-mv.Moved < 0 {
		logging.L().Warnf("negative stock: %q went to %.2f (location %s) after %s (ADR-0036)",
			name, mv.OnHandBefore-mv.Moved, locationID, source)
	}
}

// publishShrinkageStockAdjusted is the stock.adjusted a comp/waste removal
// emits for integration plugins, as publishStockAdjustedForSale does for a
// sale line: negative delta, reason "comp" or "waste". A zero move is ignored.
func publishShrinkageStockAdjusted(ctx context.Context, d *common.Deps, reason, itemID, variantID, locationID string, moved float64) {
	if moved <= 0 {
		return
	}
	if variantID != "" {
		itemID = ""
	}
	publishStockAdjusted(ctx, d, plugins.StockAdjustedEvent{
		ItemID: itemID, VariantID: variantID, DeltaQty: -moved, Reason: reason, Location: locationID,
	})
}

// shrinkageStockPending reports whether this till holds a comp/waste removal
// the main till may not have counted yet; the stock pull waits for it, as it
// does for queued sales, or adopting the main till's levels would put the
// removed stock back.
func shrinkageStockPending(ctx context.Context, d *common.Deps, repo *data.POSRepo) (bool, error) {
	cur, _, _ := d.Settings.Get(ctx, shrinkageStockPushCursorKey)
	afterAt, afterID := parseNoSalePushCursor(strings.TrimSpace(cur))
	return repo.HasShrinkageStockSince(ctx, afterAt, afterID)
}

// syncPushShrinkageStock is the joined till's comp/waste stock step of
// syncPushTick: push its removals past the cursor, advance the cursor only on
// a 200 (an older main till answering 404 keeps them queued). Returns true
// when the till was promoted mid-push.
func syncPushShrinkageStock(ctx context.Context, d *common.Deps, client *http.Client, primary, bearer string) bool {
	repo := data.NewPOSRepo(d.Db)
	cur, _, _ := d.Settings.Get(ctx, shrinkageStockPushCursorKey)
	afterAt, afterID := parseNoSalePushCursor(strings.TrimSpace(cur))
	rows, err := repo.LocalShrinkageStockSince(ctx, afterAt, afterID, shrinkageStockPushBatch)
	if err != nil {
		logging.L().Errorf("sync shrinkage stock push: read local removals: %v", err)
		return false
	}
	if len(rows) == 0 {
		return false
	}
	batch := shrinkageStockBatch(rows, "", nil)
	raw, err := json.Marshal(batch)
	if err != nil {
		return false
	}
	if !stillReplica(ctx, d) {
		promotedMidPush()
		return true
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimSuffix(primary, "/")+"/api/sync/shrinkage-stock", bytes.NewReader(raw))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := client.Do(req)
	if err != nil {
		logging.L().Infof("sync shrinkage stock push: main till unreachable (%v) — will retry", err)
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		logging.L().Warnf("sync shrinkage stock push rejected: %s — will retry", resp.Status)
		return false
	}
	kv := map[string]string{}
	if c := settledPushCursor(len(rows), func(i int) (string, string) { return rows[i].CreatedAt, rows[i].EventID }); c != "" {
		kv[shrinkageStockPushCursorKey] = c
	}
	if err := recordPushIfReplica(ctx, d, time.Now(), kv); errors.Is(err, data.ErrNotReplica) {
		promotedMidPush()
		return true
	}
	logging.L().Infof("sync push: %d comp/waste stock removal(s) journaled to the main till", len(batch))
	return false
}

// shrinkageStockBatch maps repo rows to the wire. registerID/madeByCopy let
// the rejoin replay send a restored copy's own removals under its new
// register (as it does for no-sale opens); nil keeps each row's own.
func shrinkageStockBatch(rows []data.ShrinkageStockJournal, registerID string, madeByCopy func(string) bool) []journalShrinkageStock {
	batch := make([]journalShrinkageStock, 0, len(rows))
	for _, e := range rows {
		reg := e.RegisterID
		if madeByCopy != nil && madeByCopy(e.CreatedAt) {
			reg = registerID
		}
		batch = append(batch, journalShrinkageStock{
			ID: e.EventID, CreatedAt: e.CreatedAt, Reason: e.Reason, ItemID: e.ItemID, VariantID: e.VariantID,
			Quantity: e.Quantity, RegisterID: reg, ActorID: e.ActorID,
		})
	}
	return batch
}
