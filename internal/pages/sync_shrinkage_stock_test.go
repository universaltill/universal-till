package pages

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Owner 2026-12-20: a comp or waste on a joined till takes the item out of
// the SHOP's stock, which the main till owns. It travels like a sale's stock
// decrement: journaled by the push tick to the main till, applied there once.

func newSyncShrinkageStockPrimary(t *testing.T) (*httptest.Server, *common.Deps, string) {
	t.Helper()
	primaryMux, primaryDp := newSyncSalesTestDeps(t)
	registerSyncShrinkageStock(primaryMux, primaryDp)
	tillID, err := data.NewTillsRepo(primaryDp.Db).InsertTill(context.Background(), "Replica 1", hashBearer("token-abc"))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(primaryMux)
	t.Cleanup(server.Close)
	return server, primaryDp, tillID
}

func joinTestReplica(t *testing.T, dp *common.Deps, primaryURL string) {
	t.Helper()
	for k, v := range map[string]string{"sync.primary_url": primaryURL, "sync.bearer": "token-abc"} {
		if err := dp.Settings.Set(context.Background(), k, v); err != nil {
			t.Fatal(err)
		}
	}
}

func shrinkStockOf(t *testing.T, dp *common.Deps, where string) float64 {
	t.Helper()
	var q float64
	if err := dp.Db.QueryRow(`SELECT COALESCE(SUM(quantity),0) FROM inventory WHERE ` + where).Scan(&q); err != nil {
		t.Fatal(err)
	}
	return q
}

func TestSyncPushTick_ReplicaCompAndWasteReachMainStockOnce(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	ctx := context.Background()
	server, primaryDp, _ := newSyncShrinkageStockPrimary(t)
	prevNow := salesPushNow
	salesPushNow = func() time.Time { return time.Now().Add(salesPushSettle + time.Second) }
	t.Cleanup(func() { salesPushNow = prevNow })

	replicaMux, replicaDp := newPOSTestDeps(t)
	joinTestReplica(t, replicaDp, server.URL)

	// Waste the plain item (itm1), comp a variant (var1), void another itm1.
	for _, step := range []struct{ code, reason string }{{"ABC", "waste"}, {"VAR", "comp"}, {"ABC", "void"}} {
		if _, err := replicaDp.Engine.Scan(step.code); err != nil {
			t.Fatal(err)
		}
		lines := replicaDp.Engine.Basket().Lines
		key := lines[len(lines)-1].LineKey
		if rec := posPostForm(replicaMux, "/api/pos/remove", "key="+key+"&reason="+step.reason); rec.Code != http.StatusOK {
			t.Fatalf("remove %s: %d %s", step.reason, rec.Code, rec.Body.String())
		}
	}
	client := &http.Client{Timeout: 5 * time.Second}
	for tick := 1; tick <= 2; tick++ {
		syncPushTick(ctx, replicaDp, client)
		if got := shrinkStockOf(t, primaryDp, `item_id='itm1' AND variant_id IS NULL`); got != 49 {
			t.Fatalf("tick %d: main till itm1 stock = %v, want 49 (waste once, void never)", tick, got)
		}
		if got := shrinkStockOf(t, primaryDp, `variant_id='var1'`); got != 29 {
			t.Fatalf("tick %d: main till var1 stock = %v, want 29 (comp once)", tick, got)
		}
	}
	var n int
	if err := primaryDp.Db.QueryRow(`SELECT COUNT(*) FROM stock_movements WHERE type IN ('comp','waste') AND shrinkage_event_id LIKE 'remove:%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("main till shrinkage movements = %d, want 2", n)
	}
	if v, _, _ := replicaDp.Settings.Get(ctx, shrinkageStockPushCursorKey); v == "" {
		t.Fatal("shrinkage stock push cursor not advanced after an accepted push")
	}
}

func postShrinkageStock(t *testing.T, url, bearer string, batch []journalShrinkageStock) (int, syncNoSalesResp) {
	t.Helper()
	raw, _ := json.Marshal(batch)
	req, _ := http.NewRequest(http.MethodPost, url+"/api/sync/shrinkage-stock", bytes.NewReader(raw))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out syncNoSalesResp
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestSyncShrinkageStockAPI_AuthValidationIdempotency(t *testing.T) {
	server, primaryDp, _ := newSyncShrinkageStockPrimary(t)
	now := time.Now().UTC().Format(time.RFC3339)
	good := journalShrinkageStock{ID: "remove:k1", CreatedAt: now, Reason: "waste", ItemID: "itm1", Quantity: 2}
	if code, _ := postShrinkageStock(t, server.URL, "", []journalShrinkageStock{good}); code != http.StatusUnauthorized {
		t.Fatalf("no bearer: %d, want 401", code)
	}
	batch := []journalShrinkageStock{
		good,
		{ID: "bad-void", CreatedAt: now, Reason: "void", ItemID: "itm1", Quantity: 1}, // void never moves stock
		{ID: "bad-qty", CreatedAt: now, Reason: "comp", ItemID: "itm1", Quantity: -3}, // a removal takes out
		{ID: "bad-none", CreatedAt: now, Reason: "comp", Quantity: 1},                 // no item
		{ID: "bad-time", CreatedAt: "yesterday", Reason: "comp", ItemID: "itm1", Quantity: 1},
	}
	code, out := postShrinkageStock(t, server.URL, "token-abc", batch)
	if code != http.StatusOK || out.Data.Applied != 1 || out.Data.Rejected != 4 {
		t.Fatalf("first post: %d %+v, want 200 applied=1 rejected=4", code, out.Data)
	}
	code, out = postShrinkageStock(t, server.URL, "token-abc", []journalShrinkageStock{good})
	if code != http.StatusOK || out.Data.Applied != 0 || out.Data.Skipped != 1 {
		t.Fatalf("re-send: %d %+v, want skipped=1", code, out.Data)
	}
	if got := shrinkStockOf(t, primaryDp, `item_id='itm1' AND variant_id IS NULL`); got != 48 {
		t.Fatalf("main till stock = %v, want 48", got)
	}
}

// The main till publishes stock.adjusted for an applied removal, as it does
// for a journaled sale's lines, so inventory connectors see it.
func TestSyncShrinkageStockAPI_PublishesStockAdjusted(t *testing.T) {
	server, primaryDp, _ := newSyncShrinkageStockPrimary(t)
	ch := subscribeStockAdjusted(t, primaryDp, "com.example.shrink-main")
	now := time.Now().UTC().Format(time.RFC3339)
	if code, _ := postShrinkageStock(t, server.URL, "token-abc", []journalShrinkageStock{
		{ID: "remove:k9", CreatedAt: now, Reason: "comp", VariantID: "var1", Quantity: 1},
	}); code != http.StatusOK {
		t.Fatalf("code %d", code)
	}
	e := nextStockAdjusted(t, ch)
	if e.VariantID != "var1" || e.DeltaQty != -1 || e.Reason != "comp" || e.Location != "loc_main" {
		t.Fatalf("event = %+v", e)
	}
}

// On the till where it happens, a comp/waste that moves stock publishes
// stock.adjusted and asks for a push now, exactly as a completed sale does.
func TestRemoveHandler_CompPublishesStockAdjustedAndRequestsPush(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPOSTestDeps(t)
	dp.SyncPushNow = make(chan struct{}, 1)
	ch := subscribeStockAdjusted(t, dp, "com.example.shrink-local")
	if _, err := dp.Engine.Scan("PLAIN"); err != nil {
		t.Fatal(err)
	}
	key := dp.Engine.Basket().Lines[0].LineKey
	if rec := posPostForm(mux, "/api/pos/remove", "key="+key+"&reason=waste"); rec.Code != http.StatusOK {
		t.Fatalf("code=%d", rec.Code)
	}
	e := nextStockAdjusted(t, ch)
	if e.ItemID != "itm-plain2" || e.DeltaQty != -1 || e.Reason != "waste" || e.Location != "loc_main" {
		t.Fatalf("event = %+v", e)
	}
	select {
	case <-dp.SyncPushNow:
	default:
		t.Fatal("a stock-moving removal did not request a sync push")
	}
}

// A replica with a removal the main till has not accepted yet must not adopt
// the main till's levels: they would put the wasted stock back.
func TestSyncPullTick_StockCorrections_SkippedWhileShrinkagePending(t *testing.T) {
	primary := newPullTestPrimary(t)
	ctx := t.Context()
	replica := newPullTestReplica(t, primary.server.URL)
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := replica.Db.ExecContext(ctx, `INSERT INTO stock_locations(id,name) VALUES('loc_r','Main')`); err != nil {
		t.Fatal(err)
	}
	if _, err := replica.Db.ExecContext(ctx, `INSERT INTO items(id,sku,name,base_price,is_active) VALUES('itmR','R','R',100,1)`); err != nil {
		t.Fatal(err)
	}
	if err := data.NewPOSRepo(replica.Db).RecordShrinkageRemoval(ctx, data.ShrinkageRemoval{
		ReasonCategory: "waste", ItemID: "itmR", ItemName: "R", Quantity: 1, CreatedAt: now,
		EventID: "remove:pending", LocationID: "loc_r", AllowNegative: true,
	}); err != nil {
		t.Fatal(err)
	}
	syncPullTick(ctx, replica, &http.Client{Timeout: 5 * time.Second}, func(context.Context) {})
	if primary.hitStock() {
		t.Fatal("/api/sync/stock polled while a comp/waste removal is still queued to push")
	}
}

func subscribeStockAdjusted(t *testing.T, dp *common.Deps, id string) <-chan plugins.Event {
	t.Helper()
	ctx := t.Context()
	m := &plugins.Manifest{
		ID: id, Name: id, Version: "1.0.0", Entrypoint: "./c",
		Hooks:       []plugins.ManifestHook{{Event: "stock.adjusted", Action: "sync"}},
		Permissions: []string{"events:receive"},
	}
	if err := plugins.PersistManifest(ctx, dp.Db, m, plugins.InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := plugins.GrantPermission(ctx, dp.Db, m.ID, "events:receive"); err != nil {
		t.Fatal(err)
	}
	bus := plugins.SharedBus(dp.Db)
	ch, err := bus.Subscribe(context.Background(), m.ID, []string{"stock.adjusted"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bus.Unsubscribe(m.ID) })
	return ch
}

func nextStockAdjusted(t *testing.T, ch <-chan plugins.Event) plugins.StockAdjustedEvent {
	t.Helper()
	select {
	case ev := <-ch:
		var e plugins.StockAdjustedEvent
		if err := json.Unmarshal(ev.Payload, &e); err != nil {
			t.Fatal(err)
		}
		return e
	case <-time.After(2 * time.Second):
		t.Fatal("no stock.adjusted event")
	}
	return plugins.StockAdjustedEvent{}
}
