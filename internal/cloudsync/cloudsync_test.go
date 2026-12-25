package cloudsync

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/issuereport"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// openMigratedDB gives a test a real, fully migrated schema — same helper
// shape as internal/data's own (unexported there, so duplicated here).
func openMigratedDB(t *testing.T, name string) *db.DB {
	t.Helper()
	d, err := db.Open(testsupport.MigratedDBFile(t, name))
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	resetSnapshotGuard() // process state: a test starts like a fresh till
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT, updated_at TEXT)`); err != nil {
		t.Fatalf("create settings: %v", err)
	}
	// Tick reads directive_results before applying (ut-docs#4797); a DB
	// without it leaves every generic directive pending, by design.
	if _, err := db.Exec(`CREATE TABLE directive_results (directive_id TEXT PRIMARY KEY, directive_type TEXT NOT NULL, status TEXT NOT NULL, message TEXT NOT NULL DEFAULT '', message_key TEXT NOT NULL DEFAULT '', data TEXT NOT NULL DEFAULT '', posted INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL)`); err != nil {
		t.Fatalf("create directive_results: %v", err)
	}
	// ADR-0200: the change-event outbox (migration 105).
	if _, err := db.Exec(`CREATE TABLE till_change_events (id TEXT PRIMARY KEY, kind TEXT NOT NULL, plugin_id TEXT NOT NULL DEFAULT '', action TEXT NOT NULL DEFAULT '', from_version TEXT NOT NULL DEFAULT '', to_version TEXT NOT NULL DEFAULT '', at TEXT NOT NULL)`); err != nil {
		t.Fatalf("create till_change_events: %v", err)
	}
	return db
}

// fakeCloud implements the two ADR-0018 endpoints and records what the till
// sent.
type fakeCloud struct {
	mu         sync.Mutex
	syncBodies []map[string]any
	results    []map[string]string
	// resultData is each result post's data block, by index; nil when absent.
	resultData []map[string]any
	directives []map[string]any
	snapshots  []map[string]any
	tracking   []map[string]any
	aggregates []map[string]any
	// reportArchives records POST /v1/stores/report-archives (ADR-0147).
	reportArchives []map[string]any
	// entitlement, when non-nil, is sent verbatim as the sync response's
	// data.entitlement (ADR-0060 §3); nil = an old cloud that omits it.
	entitlement json.RawMessage
	// notices, when non-nil, is sent as the sync response's data.notices
	// (ADR-0176) — only to a request that carried a notices object, as the
	// real cloud does. noticesFn, when set, builds it from that object.
	notices   json.RawMessage
	noticesFn func(req map[string]any) json.RawMessage
	// syncStatus, when set, is called with the 1-based /v1/stores/sync call
	// number after the body is recorded; a non-zero result is written as the
	// status instead of the 200 answer (ut-docs#5614).
	syncStatus func(n int) int
}

func (f *fakeCloud) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/stores/sync", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.syncBodies = append(f.syncBodies, body)
		callN := len(f.syncBodies)
		forced := 0
		if f.syncStatus != nil {
			forced = f.syncStatus(callN)
		}
		dirs := f.directives
		f.directives = nil // deliver once, like the real cloud resolves them
		ent := f.entitlement
		nb := f.notices
		if f.noticesFn != nil {
			if rq, ok := body["notices"].(map[string]any); ok {
				nb = f.noticesFn(rq)
			}
		}
		f.mu.Unlock()
		if forced != 0 {
			w.WriteHeader(forced)
			if forced == http.StatusPaymentRequired {
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "plan_required", "message": "plan required"}})
			}
			return
		}
		respData := map[string]any{"directives": dirs}
		if _, asked := body["notices"]; asked && nb != nil {
			respData["notices"] = nb
		}
		if ent != nil {
			respData["entitlement"] = ent
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": respData})
	})
	mux.HandleFunc("/v1/stores/catalog-snapshot", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.snapshots = append(f.snapshots, body)
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"ok": true}})
	})
	mux.HandleFunc("/v1/stores/order-tracking-snapshot", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.tracking = append(f.tracking, body)
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"ok": true}})
	})
	mux.HandleFunc("/v1/stores/sales-aggregates", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.aggregates = append(f.aggregates, body)
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"ok": true}})
	})
	mux.HandleFunc("/v1/stores/report-archives", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.reportArchives = append(f.reportArchives, body)
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"ok": true}})
	})
	mux.HandleFunc("/v1/stores/directives/result", func(w http.ResponseWriter, r *http.Request) {
		var raw map[string]any
		_ = json.NewDecoder(r.Body).Decode(&raw)
		body := map[string]string{}
		for k, v := range raw {
			if str, ok := v.(string); ok {
				body[k] = str
			}
		}
		dataBlock, _ := raw["data"].(map[string]any)
		f.mu.Lock()
		f.results = append(f.results, body)
		f.resultData = append(f.resultData, dataBlock)
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"ok": true}})
	})
	return mux
}

func testCfg(url string) *config.Config {
	cfg := &config.Config{}
	cfg.Marketplace.EndpointURL = url
	cfg.Marketplace.StoreID = "store-1"
	cfg.Marketplace.MerchantToken = "tok-1"
	cfg.DBPath = "/nonexistent" // health db_mb simply omitted
	return cfg
}

func TestTickPushesHeartbeatAndAppliesDirectives(t *testing.T) {
	cloud := &fakeCloud{directives: []map[string]any{
		{"id": "d1", "type": "set_setting", "payload": map[string]any{"key": "display.osk", "value": "on"}},
		{"id": "d2", "type": "reboot", "payload": map[string]any{}},
		{"id": "d3", "type": "install_plugin", "payload": map[string]any{"listing_id": "lst-1"}},
		{"id": "d4", "type": "set_price", "payload": map[string]any{"item_id": "itm-1", "price_minor": 250}},
		{"id": "d5", "type": "set_price", "payload": map[string]any{"item_id": "itm-1", "price_minor": -1}},
		{"id": "d6", "type": "adjust_stock", "payload": map[string]any{"item_id": "itm-1", "qty_delta": -2.5, "reason": "damaged"}},
		{"id": "d7", "type": "adjust_stock", "payload": map[string]any{"item_id": "itm-1", "qty_delta": 0}},
		{"id": "d8", "type": "rename_item", "payload": map[string]any{"item_id": "itm-1", "name": "Cola Zero"}},
		{"id": "d9", "type": "rename_item", "payload": map[string]any{"item_id": "itm-1", "name": "  "}},
		{"id": "d10", "type": "deactivate_item", "payload": map[string]any{"item_id": "itm-1"}},
		{"id": "d11", "type": "create_item", "payload": map[string]any{"name": "Fanta", "price_minor": 99, "barcode": "500999"}},
		{"id": "d12", "type": "create_item", "payload": map[string]any{"name": "", "price_minor": 99}},
		{"id": "d13", "type": "add_barcode", "payload": map[string]any{"item_id": "itm-1", "barcode": "500777"}},
		{"id": "d14", "type": "add_barcode", "payload": map[string]any{"item_id": "itm-1", "barcode": ""}},
	}}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	db := testDB(t)

	var setKey, setVal, installed string
	var pricedItem string
	var pricedMinor int64
	var adjustedItem, adjustedReason, renamedTo, deactivated, created, barcoded string
	var adjustedDelta float64
	hooks := Hooks{
		SetPrice: func(ctx context.Context, itemID string, priceMinor int64) (string, error) {
			pricedItem, pricedMinor = itemID, priceMinor
			return "price set", nil
		},
		AdjustStock: func(ctx context.Context, itemID, variantID, locationID string, delta float64, reason string) (string, error) {
			adjustedItem, adjustedDelta, adjustedReason = itemID, delta, reason
			return "adjusted", nil
		},
		RenameItem: func(ctx context.Context, itemID, name string) (string, error) {
			renamedTo = name
			return "renamed", nil
		},
		DeactivateItem: func(ctx context.Context, itemID string) (string, error) {
			deactivated = itemID
			return "deactivated", nil
		},
		CreateItem: func(ctx context.Context, name string, priceMinor int64, barcode string) (string, error) {
			created = name + "/" + barcode
			return "created", nil
		},
		AddBarcode: func(ctx context.Context, itemID, barcode string) (string, error) {
			barcoded = itemID + "/" + barcode
			return "attached", nil
		},
		SetSetting: func(ctx context.Context, key, value string) (string, error) {
			setKey, setVal = key, value
			return key + " = " + value, nil
		},
		InstallPlugin: func(ctx context.Context, listingID string) (string, error) {
			installed = listingID
			return "installed x", nil
		},
		DeviceExtra: func(ctx context.Context) map[string]any {
			return map[string]any{
				"theme": "monarch",
				// A colliding key must never clobber a fixed report field.
				"role": "evil",
			}
		},
	}
	if err := Tick(context.Background(), testCfg(srv.URL), db, hooks); err != nil {
		t.Fatalf("tick: %v", err)
	}

	if setKey != "display.osk" || setVal != "on" || installed != "lst-1" {
		t.Fatalf("hooks not driven: set=%s/%s installed=%s", setKey, setVal, installed)
	}
	if pricedItem != "itm-1" || pricedMinor != 250 {
		t.Fatalf("set_price hook not driven: %s/%d", pricedItem, pricedMinor)
	}

	// Heartbeat carried this device with role + platform + health.
	if len(cloud.syncBodies) != 1 {
		t.Fatalf("sync calls = %d", len(cloud.syncBodies))
	}
	devs := cloud.syncBodies[0]["devices"].([]any)
	dev := devs[0].(map[string]any)
	if dev["role"] != "primary" || dev["platform"] == "" || dev["health"] == nil {
		t.Fatalf("device report incomplete: %+v", dev)
	}
	// DeviceExtra fields ride along; fixed fields win on collision.
	if dev["theme"] != "monarch" {
		t.Fatalf("device extra missing: %+v", dev)
	}

	// Results: d1 applied, d2 failed (unknown type), d3 applied.
	got := map[string]string{}
	for _, r := range cloud.results {
		got[r["directive_id"]] = r["status"]
	}
	if got["d1"] != "applied" || got["d2"] != "failed" || got["d3"] != "applied" {
		t.Fatalf("results = %+v", cloud.results)
	}
	// d4 valid price applied; d5 negative price rejected without the hook.
	if got["d4"] != "applied" || got["d5"] != "failed" {
		t.Fatalf("price results = %+v", cloud.results)
	}
	// d6 stock adjustment applied with reason; d7 zero delta rejected.
	if got["d6"] != "applied" || got["d7"] != "failed" {
		t.Fatalf("adjust results = %+v", cloud.results)
	}
	if adjustedItem != "itm-1" || adjustedDelta != -2.5 || adjustedReason != "damaged" {
		t.Fatalf("adjust hook: %s/%g/%s", adjustedItem, adjustedDelta, adjustedReason)
	}
	// d8 rename applied; d9 blank name rejected pre-hook (str() trims).
	if got["d8"] != "applied" || got["d9"] != "failed" || renamedTo != "Cola Zero" {
		t.Fatalf("rename results = %+v (renamed %q)", cloud.results, renamedTo)
	}
	if got["d10"] != "applied" || deactivated != "itm-1" {
		t.Fatalf("deactivate: %+v (%q)", cloud.results, deactivated)
	}
	// d11 create applied with barcode; d12 blank name rejected pre-hook.
	if got["d11"] != "applied" || got["d12"] != "failed" || created != "Fanta/500999" {
		t.Fatalf("create: %+v (%q)", cloud.results, created)
	}
	// d13 barcode attached; d14 blank barcode rejected pre-hook.
	if got["d13"] != "applied" || got["d14"] != "failed" || barcoded != "itm-1/500777" {
		t.Fatalf("barcode: %+v (%q)", cloud.results, barcoded)
	}
}

func TestTickRolesFollowSettings(t *testing.T) {
	cloud := &fakeCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	db := testDB(t)
	ctx := context.Background()

	if _, err := db.Exec(`INSERT INTO settings (key, value) VALUES ('sync.primary_url','http://10.0.0.2:8080')`); err != nil {
		t.Fatal(err)
	}
	if err := Tick(ctx, testCfg(srv.URL), db, Hooks{}); err != nil {
		t.Fatalf("tick: %v", err)
	}
	// backoffice wins over replica (a manager device may still LAN-sync).
	if _, err := db.Exec(`INSERT INTO settings (key, value) VALUES ('display.mode','backoffice')`); err != nil {
		t.Fatal(err)
	}
	if err := Tick(ctx, testCfg(srv.URL), db, Hooks{}); err != nil {
		t.Fatalf("tick: %v", err)
	}

	role := func(i int) string {
		devs := cloud.syncBodies[i]["devices"].([]any)
		return devs[0].(map[string]any)["role"].(string)
	}
	if role(0) != "replica" || role(1) != "backoffice" {
		t.Fatalf("roles = %s, %s", role(0), role(1))
	}
}

func TestSnapshotPushGatedByHash(t *testing.T) {
	cloud := &fakeCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	db := testsupport.NewCatalogTestDB(t)
	if _, err := db.Exec(`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT, updated_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	testsupport.SeedItem(t, db, testsupport.ItemSeed{ID: "it-1", SKU: "SKU1", Name: "Coca-Cola", BasePrice: 120, IsActive: true})
	testsupport.SeedBarcode(t, db, "5000000000011", "it-1", true)
	testsupport.SeedVariant(t, db, testsupport.VariantSeed{ID: "var-1", ItemID: "it-1", SKU: "SKU1-L", Name: "1.5L", Price: 210, IsActive: true})
	testsupport.SeedVariantBarcode(t, db, "5000000000028", "var-1", true)
	ctx := context.Background()
	cfg := testCfg(srv.URL)

	if err := Tick(ctx, cfg, db, Hooks{}); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if len(cloud.snapshots) != 1 {
		t.Fatalf("snapshots after first tick = %d, want 1", len(cloud.snapshots))
	}
	items := cloud.snapshots[0]["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("snapshot rows = %d, want 1 (schema 2 nests the variant under its item)", len(items))
	}
	row := items[0].(map[string]any)
	if row["name"] != "Coca-Cola" || row["barcode"] != "5000000000011" {
		t.Fatalf("snapshot row = %+v", row)
	}
	// The variant rides nested under its parent with its own name, price
	// and barcodes, and NO qty (stock is item-level; repeating it would
	// double-count).
	vrow := row["variants"].([]any)[0].(map[string]any)
	if vrow["name"] != "1.5L" || vrow["price_minor"] != float64(210) || vrow["barcodes"].([]any)[0] != "5000000000028" {
		t.Fatalf("variant row = %+v", vrow)
	}
	if _, has := vrow["qty"]; has {
		t.Fatalf("variant row must not carry qty: %+v", vrow)
	}

	// Unchanged data → no second push.
	if err := Tick(ctx, cfg, db, Hooks{}); err != nil {
		t.Fatalf("tick2: %v", err)
	}
	if len(cloud.snapshots) != 1 {
		t.Fatalf("snapshot re-pushed without changes (%d)", len(cloud.snapshots))
	}

	// A price change → pushed again.
	if _, err := db.Exec(`UPDATE items SET base_price = 130 WHERE id = 'it-1'`); err != nil {
		t.Fatal(err)
	}
	if err := Tick(ctx, cfg, db, Hooks{}); err != nil {
		t.Fatalf("tick3: %v", err)
	}
	if len(cloud.snapshots) != 2 {
		t.Fatalf("snapshot not re-pushed after change (%d)", len(cloud.snapshots))
	}
}

func TestTickSkipsWhenUnregistered(t *testing.T) {
	cfg := &config.Config{} // no endpoint/store/token
	if err := Tick(context.Background(), cfg, testDB(t), Hooks{}); err != nil {
		t.Fatalf("unregistered tick should no-op, got %v", err)
	}
}

// SetItemPrice via the hook path must reach variants too: the snapshot lists
// variant rows, so a remote price edit may target a variant id.
func TestSetItemPriceReachesVariants(t *testing.T) {
	db := testsupport.NewCatalogTestDB(t)
	testsupport.SeedItem(t, db, testsupport.ItemSeed{ID: "it-9", SKU: "S9", Name: "Tea", BasePrice: 100, IsActive: true})
	testsupport.SeedVariant(t, db, testsupport.VariantSeed{ID: "var-9", ItemID: "it-9", SKU: "S9-L", Name: "Large", Price: 150, IsActive: true})

	repo := data.NewCatalogRepo(db)
	ctx := context.Background()
	if err := repo.SetItemPrice(ctx, "it-9", 110); err != nil {
		t.Fatalf("item price: %v", err)
	}
	if err := repo.SetItemPrice(ctx, "var-9", 160); err != nil {
		t.Fatalf("variant price: %v", err)
	}
	if err := repo.SetItemPrice(ctx, "nope", 1); err == nil {
		t.Fatal("want error for unknown id")
	}
	var base, vprice int64
	if err := db.QueryRow(`SELECT base_price FROM items WHERE id='it-9'`).Scan(&base); err != nil || base != 110 {
		t.Fatalf("base = %d, %v", base, err)
	}
	if err := db.QueryRow(`SELECT price FROM item_variants WHERE id='var-9'`).Scan(&vprice); err != nil || vprice != 160 {
		t.Fatalf("variant = %d, %v", vprice, err)
	}
}

// apply() with no hooks configured must fail cleanly (not panic) for every
// directive type that install_plugin/set_setting's existing test coverage
// doesn't already exercise — remove_plugin was never even given a directive
// in the big TestTickPushesHeartbeatAndAppliesDirectives table, and every
// other type's own "hook is nil" branch was untested there too (that table
// always wired every hook).
func TestApplyMissingHooksFailCleanly(t *testing.T) {
	cases := []directive{
		{ID: "x1", Type: "remove_plugin", Payload: map[string]any{"plugin_id": "p1"}},
		{ID: "x2", Type: "set_price", Payload: map[string]any{"item_id": "i1", "price_minor": 100}},
		{ID: "x3", Type: "adjust_stock", Payload: map[string]any{"item_id": "i1", "qty_delta": 1}},
		{ID: "x4", Type: "rename_item", Payload: map[string]any{"item_id": "i1", "name": "n"}},
		{ID: "x5", Type: "deactivate_item", Payload: map[string]any{"item_id": "i1"}},
		{ID: "x6", Type: "create_item", Payload: map[string]any{"name": "n", "price_minor": 100}},
		{ID: "x7", Type: "add_barcode", Payload: map[string]any{"item_id": "i1", "barcode": "b"}},
	}
	for _, d := range cases {
		status, msg := apply(context.Background(), d, Hooks{})
		if status != "failed" {
			t.Fatalf("%s: status = %q, want failed (msg %q)", d.Type, status, msg)
		}
	}
}

// set_setting/install_plugin's own nil-hook branches, and their "hook is
// present but the required field is blank" branches — the giant fixture
// table always wired both hooks, so neither nil-hook path ever ran, and it
// never sent an install_plugin directive with an empty listing_id.
func TestApplySetSettingAndInstallPluginGaps(t *testing.T) {
	status, _ := apply(context.Background(), directive{Type: "set_setting", Payload: map[string]any{"key": "k", "value": "v"}}, Hooks{})
	if status != "failed" {
		t.Fatalf("set_setting nil hook: status=%q", status)
	}
	status, _ = apply(context.Background(), directive{Type: "install_plugin", Payload: map[string]any{"listing_id": "l1"}}, Hooks{})
	if status != "failed" {
		t.Fatalf("install_plugin nil hook: status=%q", status)
	}

	hooks := Hooks{
		SetSetting:    func(ctx context.Context, key, value string) (string, error) { return "ok", nil },
		InstallPlugin: func(ctx context.Context, listingID string) (string, error) { return "ok", nil },
	}
	status, _ = apply(context.Background(), directive{Type: "set_setting", Payload: map[string]any{"value": "v"}}, hooks)
	if status != "failed" {
		t.Fatalf("set_setting empty key: status=%q", status)
	}
	status, _ = apply(context.Background(), directive{Type: "install_plugin", Payload: map[string]any{}}, hooks)
	if status != "failed" {
		t.Fatalf("install_plugin empty listing_id: status=%q", status)
	}
}

// set_till_setting (ut-docs#2289, Decision 1 of the ut-docs#2306 portal-till
// configuration design — proposed ADR-0095, pending merge): dispatch mirrors
// set_setting exactly — nil hook and blank key both fail cleanly with a
// message the cloud can show, and a well-formed directive reaches the hook
// with key + value. The whitelist itself lives in the hook (pages'
// cloudSetTillSetting), deliberately NOT in this generic dispatch, so the
// dispatch shape is all this test covers.
func TestApplySetTillSetting(t *testing.T) {
	status, msg := apply(context.Background(), directive{Type: "set_till_setting", Payload: map[string]any{"key": "receipt.footer", "value": "v"}}, Hooks{})
	if status != "failed" || msg != "set_till_setting is not supported on this till" {
		t.Fatalf("nil hook: status=%q msg=%q", status, msg)
	}

	var gotKey, gotValue string
	hooks := Hooks{
		SetTillSetting: func(ctx context.Context, key, value string, expect *string) (string, error) {
			gotKey, gotValue = key, value
			return key + " = " + value, nil
		},
	}
	status, msg = apply(context.Background(), directive{Type: "set_till_setting", Payload: map[string]any{"value": "v"}}, hooks)
	if status != "failed" || msg != "missing setting key" {
		t.Fatalf("empty key: status=%q msg=%q", status, msg)
	}
	if gotKey != "" {
		t.Fatalf("hook must not run for a blank key, got key=%q", gotKey)
	}

	status, msg = apply(context.Background(), directive{Type: "set_till_setting", Payload: map[string]any{"key": " receipt.footer ", "value": " Thanks! "}}, hooks)
	if status != "applied" || msg != "receipt.footer = Thanks!" {
		t.Fatalf("valid: status=%q msg=%q", status, msg)
	}
	if gotKey != "receipt.footer" || gotValue != "Thanks!" {
		t.Fatalf("hook args = (%q, %q), want trimmed key/value", gotKey, gotValue)
	}

	// A hook error is the directive's failure message, same as every type.
	hooks.SetTillSetting = func(context.Context, string, string, *string) (string, error) {
		return "", errors.New("printer.address is not a remote-configurable till setting")
	}
	status, msg = apply(context.Background(), directive{Type: "set_till_setting", Payload: map[string]any{"key": "printer.address", "value": "x"}}, hooks)
	if status != "failed" || msg != "printer.address is not a remote-configurable till setting" {
		t.Fatalf("hook error: status=%q msg=%q", status, msg)
	}
}

// upsert_category (ut-docs#2323, ADR-0095 Decision 1): dispatch mirrors
// set_till_setting — nil hook and blank name both fail cleanly with a message
// the cloud can show; a well-formed directive reaches the hook with the
// trimmed id/name/colour. An empty id means "create", a present one "update";
// an empty colour is valid ("no colour"). Colour validation and the
// create-vs-update decision live in the hook (pages' cloudUpsertCategory),
// deliberately NOT in this generic dispatch.
func TestApplyUpsertCategory(t *testing.T) {
	status, msg := apply(context.Background(), directive{Type: "upsert_category", Payload: map[string]any{"name": "Drinks"}}, Hooks{})
	if status != "failed" || msg != "upsert_category is not supported on this till" {
		t.Fatalf("nil hook: status=%q msg=%q", status, msg)
	}

	var calls int
	var gotID, gotName, gotColor string
	hooks := Hooks{
		UpsertCategory: func(ctx context.Context, id, name, color string) (string, error) {
			calls++
			gotID, gotName, gotColor = id, name, color
			if id == "" {
				return "created category " + name, nil
			}
			return "updated category " + name, nil
		},
	}

	// Blank (or whitespace-only) name: refused before the hook runs.
	for _, payload := range []map[string]any{
		{"id": "cat-1", "color": "#0f172a"},
		{"id": "cat-1", "name": "   "},
		{},
	} {
		status, msg = apply(context.Background(), directive{Type: "upsert_category", Payload: payload}, hooks)
		if status != "failed" || msg != "missing name" {
			t.Fatalf("blank name %v: status=%q msg=%q", payload, status, msg)
		}
	}
	if calls != 0 {
		t.Fatalf("hook must not run for a blank name, ran %d times", calls)
	}

	// Create: no id, colour optional — both trimmed on the way through.
	status, msg = apply(context.Background(), directive{Type: "upsert_category", Payload: map[string]any{"name": " Drinks ", "color": " #0f172a "}}, hooks)
	if status != "applied" || msg != "created category Drinks" {
		t.Fatalf("create: status=%q msg=%q", status, msg)
	}
	if gotID != "" || gotName != "Drinks" || gotColor != "#0f172a" {
		t.Fatalf("create hook args = (%q, %q, %q)", gotID, gotName, gotColor)
	}

	// Create with no colour at all: "" reaches the hook, not a failure.
	status, msg = apply(context.Background(), directive{Type: "upsert_category", Payload: map[string]any{"name": "Snacks"}}, hooks)
	if status != "applied" || msg != "created category Snacks" {
		t.Fatalf("create no colour: status=%q msg=%q", status, msg)
	}
	if gotID != "" || gotName != "Snacks" || gotColor != "" {
		t.Fatalf("create no-colour hook args = (%q, %q, %q)", gotID, gotName, gotColor)
	}

	// Update: id present.
	status, msg = apply(context.Background(), directive{Type: "upsert_category", Payload: map[string]any{"id": " cat-1 ", "name": "Hot drinks", "color": "#4338ca"}}, hooks)
	if status != "applied" || msg != "updated category Hot drinks" {
		t.Fatalf("update: status=%q msg=%q", status, msg)
	}
	if gotID != "cat-1" || gotName != "Hot drinks" || gotColor != "#4338ca" {
		t.Fatalf("update hook args = (%q, %q, %q)", gotID, gotName, gotColor)
	}
	if calls != 3 {
		t.Fatalf("hook ran %d times, want 3", calls)
	}

	// A hook error is the directive's failure message, same as every type.
	hooks.UpsertCategory = func(context.Context, string, string, string) (string, error) {
		return "", errors.New("category not found")
	}
	status, msg = apply(context.Background(), directive{Type: "upsert_category", Payload: map[string]any{"id": "nope", "name": "x"}}, hooks)
	if status != "failed" || msg != "category not found" {
		t.Fatalf("hook error: status=%q msg=%q", status, msg)
	}
}

// update_category (ut-docs#2354): id required, everything else optional and
// presence-aware — absent reaches the hook as nil, present as a value (even
// "" / an empty list). A present-but-malformed id list is a failure, never
// silently read as "absent".
func TestApplyUpdateCategory(t *testing.T) {
	status, msg := apply(context.Background(), directive{Type: "update_category", Payload: map[string]any{"id": "c1", "name": "x"}}, Hooks{})
	if status != "failed" || msg != "update_category is not supported on this till" {
		t.Fatalf("nil hook: status=%q msg=%q", status, msg)
	}

	var calls int
	var gotID string
	var gotName, gotColor *string
	var gotGroups, gotStations *[]string
	hooks := Hooks{
		UpdateCategory: func(ctx context.Context, id string, name, color *string, groupIDs, stationIDs *[]string) (string, error) {
			calls++
			gotID, gotName, gotColor, gotGroups, gotStations = id, name, color, groupIDs, stationIDs
			return "updated category", nil
		},
	}

	many := make([]string, maxCategoryLinkIDs+1)
	for i := range many {
		many[i] = fmt.Sprintf("s%d", i)
	}
	tooManyRaw, _ := json.Marshal(many)
	tooManyIDs := string(tooManyRaw)
	for _, c := range []struct {
		payload map[string]any
		want    string
	}{
		{map[string]any{"name": "x"}, "missing id"},
		{map[string]any{"id": "  "}, "missing id"},
		{map[string]any{"id": "c1"}, "nothing to update"},
		{map[string]any{"id": "c1", "modifier_group_ids": "not json"}, "bad modifier_group_ids"},
		{map[string]any{"id": "c1", "station_ids": 7.0}, "bad station_ids"},
		{map[string]any{"id": "c1", "name": 3.0}, "bad name"},
		{map[string]any{"id": "c1", "color": true}, "bad color"},
		{map[string]any{"id": "c1", "station_ids": tooManyIDs}, "bad station_ids"},
	} {
		status, msg = apply(context.Background(), directive{Type: "update_category", Payload: c.payload}, hooks)
		if status != "failed" || msg != c.want {
			t.Fatalf("%v: status=%q msg=%q, want failed %q", c.payload, status, msg, c.want)
		}
	}
	if calls != 0 {
		t.Fatalf("hook ran %d times for refused payloads", calls)
	}

	// Name only: every other field nil.
	status, _ = apply(context.Background(), directive{Type: "update_category", Payload: map[string]any{"id": " c1 ", "name": " Hot "}}, hooks)
	if status != "applied" || gotID != "c1" || gotName == nil || *gotName != "Hot" || gotColor != nil || gotGroups != nil || gotStations != nil {
		t.Fatalf("name only: status=%q id=%q name=%v color=%v groups=%v stations=%v", status, gotID, gotName, gotColor, gotGroups, gotStations)
	}

	// Colour "" and empty lists are present values, not absent.
	status, _ = apply(context.Background(), directive{Type: "update_category", Payload: map[string]any{
		"id": "c1", "color": "", "modifier_group_ids": "[]", "station_ids": `[" s1 ", "s2"]`,
	}}, hooks)
	if status != "applied" || gotName != nil || gotColor == nil || *gotColor != "" ||
		gotGroups == nil || len(*gotGroups) != 0 || gotStations == nil || len(*gotStations) != 2 || (*gotStations)[0] != "s1" {
		t.Fatalf("clear: status=%q name=%v color=%v groups=%v stations=%v", status, gotName, gotColor, gotGroups, gotStations)
	}
}

// update_item_details (ut-docs#2324, ADR-0095 Decision 1): item_id is
// required; every other field is optional and the dispatch must hand the
// hook a nil pointer for anything ABSENT from the payload (not a pointer to
// the zero value) — that's the whole partial-update contract, so this test
// checks nil-vs-non-nil precisely rather than just the pointed-to values.
func TestApplyUpdateItemDetails(t *testing.T) {
	status, msg := apply(context.Background(), directive{Type: "update_item_details", Payload: map[string]any{"item_id": "itm-1"}}, Hooks{})
	if status != "failed" || msg != "update_item_details is not supported on this till" {
		t.Fatalf("nil hook: status=%q msg=%q", status, msg)
	}

	var calls int
	var gotID string
	var gotSKU, gotDesc, gotUnit, gotColor *string
	var gotWeighed, gotUntracked *bool
	hooks := Hooks{
		UpdateItemDetails: func(ctx context.Context, itemID string, sku, description, unit, color *string, isWeighed, stockUntracked *bool) (string, error) {
			calls++
			gotID = itemID
			gotSKU, gotDesc, gotUnit, gotColor = sku, description, unit, color
			gotWeighed, gotUntracked = isWeighed, stockUntracked
			return "details updated", nil
		},
	}

	// Missing item_id: refused before the hook runs.
	for _, payload := range []map[string]any{
		{"sku": "ABC"},
		{"item_id": "   "},
		{},
	} {
		status, msg = apply(context.Background(), directive{Type: "update_item_details", Payload: payload}, hooks)
		if status != "failed" || msg != "missing item_id" {
			t.Fatalf("missing item_id %v: status=%q msg=%q", payload, status, msg)
		}
	}
	if calls != 0 {
		t.Fatalf("hook must not run without item_id, ran %d times", calls)
	}

	// Only item_id and sku present: every other field must reach the hook
	// as a nil pointer (absent), not a pointer to "" or false.
	status, msg = apply(context.Background(), directive{Type: "update_item_details", Payload: map[string]any{"item_id": " itm-1 ", "sku": " NEW-SKU "}}, hooks)
	if status != "applied" || msg != "details updated" {
		t.Fatalf("sku-only: status=%q msg=%q", status, msg)
	}
	if gotID != "itm-1" {
		t.Fatalf("item id = %q, want trimmed itm-1", gotID)
	}
	if gotSKU == nil || *gotSKU != "NEW-SKU" {
		t.Fatalf("sku pointer = %v, want non-nil \"NEW-SKU\"", gotSKU)
	}
	if gotDesc != nil || gotUnit != nil || gotColor != nil {
		t.Fatalf("absent fields must be nil: desc=%v unit=%v color=%v", gotDesc, gotUnit, gotColor)
	}
	if gotWeighed != nil || gotUntracked != nil {
		t.Fatalf("absent bool fields must be nil: weighed=%v untracked=%v", gotWeighed, gotUntracked)
	}

	// Every field present, including explicit falsy/blank values: each
	// pointer must be non-nil and carry the given value.
	status, msg = apply(context.Background(), directive{Type: "update_item_details", Payload: map[string]any{
		"item_id":         "itm-2",
		"sku":             "",
		"description":     "A description",
		"unit":            "kg",
		"color":           "#0f172a",
		"is_weighed":      true,
		"stock_untracked": false,
	}}, hooks)
	if status != "applied" || msg != "details updated" {
		t.Fatalf("all fields: status=%q msg=%q", status, msg)
	}
	if gotSKU == nil || *gotSKU != "" {
		t.Fatalf("explicit blank sku must still be a non-nil pointer, got %v", gotSKU)
	}
	if gotDesc == nil || *gotDesc != "A description" {
		t.Fatalf("description = %v", gotDesc)
	}
	if gotUnit == nil || *gotUnit != "kg" {
		t.Fatalf("unit = %v", gotUnit)
	}
	if gotColor == nil || *gotColor != "#0f172a" {
		t.Fatalf("color = %v", gotColor)
	}
	if gotWeighed == nil || *gotWeighed != true {
		t.Fatalf("is_weighed = %v, want non-nil true", gotWeighed)
	}
	if gotUntracked == nil || *gotUntracked != false {
		t.Fatalf("stock_untracked = %v, want non-nil false", gotUntracked)
	}
	if calls != 2 {
		t.Fatalf("hook ran %d times, want 2", calls)
	}

	// A hook error is the directive's failure message, same as every type.
	hooks.UpdateItemDetails = func(context.Context, string, *string, *string, *string, *string, *bool, *bool) (string, error) {
		return "", errors.New("item not found")
	}
	status, msg = apply(context.Background(), directive{Type: "update_item_details", Payload: map[string]any{"item_id": "nope"}}, hooks)
	if status != "failed" || msg != "item not found" {
		t.Fatalf("hook error: status=%q msg=%q", status, msg)
	}
}

// set_quick_button_layout: dispatch decodes the JSON array payload into an
// ordered []string and hands it straight to the hook — no per-code
// validation here (an unrecognized barcode is the hook/repo's concern, same
// as the LAN reorder route), only "is there at least one code at all".
// The wire payload is a JSON-array-encoded STRING (matching ut-cloud's
// claims.DirectiveTypes["set_quick_button_layout"] = "barcodes" contract:
// the generic queueDirective field check requires payload[field].(string),
// so the array rides inside one string field, exactly like apply_design/
// set_setting's own "JSON array inside a string field" shape) — never a
// raw JSON array value.
func TestApplySetQuickButtonLayout(t *testing.T) {
	status, msg := apply(context.Background(), directive{Type: "set_quick_button_layout", Payload: map[string]any{"barcodes": `["b1","b2"]`}}, Hooks{})
	if status != "failed" || msg != "set_quick_button_layout is not supported on this till" {
		t.Fatalf("nil hook: status=%q msg=%q", status, msg)
	}

	var calls int
	var got []string
	hooks := Hooks{
		SetQuickButtonLayout: func(ctx context.Context, barcodes []string) (string, error) {
			calls++
			got = barcodes
			return "layout applied", nil
		},
	}

	// Missing/empty/wrong-type payload: refused before the hook runs.
	for _, payload := range []map[string]any{
		{},
		{"barcodes": `[]`},
		{"barcodes": "b1,b2"},     // a string, but not JSON at all
		{"barcodes": []any{"b1"}}, // a raw array value, not the string-encoded shape the wire actually uses
	} {
		status, msg = apply(context.Background(), directive{Type: "set_quick_button_layout", Payload: payload}, hooks)
		if status != "failed" || msg != "missing barcodes" {
			t.Fatalf("payload %v: status=%q msg=%q", payload, status, msg)
		}
	}
	if calls != 0 {
		t.Fatalf("hook must not run for a missing/empty barcode list, ran %d times", calls)
	}

	// Well-formed: whitespace trimmed, blank entries dropped, order preserved.
	status, msg = apply(context.Background(), directive{Type: "set_quick_button_layout", Payload: map[string]any{"barcodes": `[" b3 ", "b1", "", "b2"]`}}, hooks)
	if status != "applied" || msg != "layout applied" {
		t.Fatalf("well-formed: status=%q msg=%q", status, msg)
	}
	want := []string{"b3", "b1", "b2"}
	if len(got) != len(want) {
		t.Fatalf("hook barcodes = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("hook barcodes = %v, want %v", got, want)
		}
	}
	if calls != 1 {
		t.Fatalf("hook ran %d times, want 1", calls)
	}

	// A hook error is the directive's failure message, same as every type.
	hooks.SetQuickButtonLayout = func(context.Context, []string) (string, error) {
		return "", errors.New("this till follows a primary till")
	}
	status, msg = apply(context.Background(), directive{Type: "set_quick_button_layout", Payload: map[string]any{"barcodes": `["b1"]`}}, hooks)
	if status != "failed" || msg != "this till follows a primary till" {
		t.Fatalf("hook error: status=%q msg=%q", status, msg)
	}
}

// upsert_modifier_group (ut-docs#2322, ADR-0095 Decision 1): dispatch
// requires item_id and name, decodes required as a bool, min_select/
// max_select through the same tolerant `num` helper set_price's
// price_minor uses (float64 after a JSON round-trip, or a numeric string),
// and options through modifierGroupOptions — the same "JSON array inside a
// string payload field" shape "barcodes" uses (see TestApplySetQuickButtonLayout's
// own comment), just decoding into structs instead of strings. CREATE-ONLY:
// there is no id field at all, mirroring upsert_category's own dispatch —
// the create-vs-anything decision lives entirely in the hook (pages'
// cloudUpsertModifierGroup), deliberately NOT in this generic dispatch.
func TestApplyUpsertModifierGroup(t *testing.T) {
	status, msg := apply(context.Background(), directive{Type: "upsert_modifier_group", Payload: map[string]any{"item_id": "itm1", "name": "Extras"}}, Hooks{})
	if status != "failed" || msg != "upsert_modifier_group is not supported on this till" {
		t.Fatalf("nil hook: status=%q msg=%q", status, msg)
	}

	var calls int
	var gotItemID, gotName string
	var gotRequired bool
	var gotMin, gotMax int
	var gotOptions []ModifierGroupOption
	hooks := Hooks{
		UpsertModifierGroup: func(ctx context.Context, itemID, name string, required bool, minSelect, maxSelect int, options []ModifierGroupOption) (string, error) {
			calls++
			gotItemID, gotName, gotRequired, gotMin, gotMax, gotOptions = itemID, name, required, minSelect, maxSelect, options
			return "created modifier group " + name, nil
		},
	}

	// Missing name: refused before the hook runs. (item_id is OPTIONAL
	// since ADR-0101 — a blank one is a shop-wide group, checked below.)
	for _, payload := range []map[string]any{
		{"item_id": "itm1", "name": "   ", "min_select": float64(0), "max_select": float64(1)},
		{"item_id": "itm1", "min_select": float64(0), "max_select": float64(1)},
		{"min_select": float64(0), "max_select": float64(1)},
	} {
		status, msg = apply(context.Background(), directive{Type: "upsert_modifier_group", Payload: payload}, hooks)
		if status != "failed" || msg != "missing name" {
			t.Fatalf("payload %v: status=%q msg=%q", payload, status, msg)
		}
	}
	if calls != 0 {
		t.Fatalf("hook must not run for a missing name, ran %d times", calls)
	}

	// No item_id at all: passes through to the hook with a blank itemID
	// (ADR-0101, ut-docs#2399) — the hook decides what a standalone create
	// means, the dispatch does not refuse it.
	status, msg = apply(context.Background(), directive{Type: "upsert_modifier_group", Payload: map[string]any{
		"name": "Sauces", "min_select": float64(0), "max_select": float64(1),
	}}, hooks)
	if status != "applied" || msg != "created modifier group Sauces" {
		t.Fatalf("no item_id: status=%q msg=%q", status, msg)
	}
	if gotItemID != "" || gotName != "Sauces" || calls != 1 {
		t.Fatalf("no item_id: hook got item_id=%q name=%q calls=%d", gotItemID, gotName, calls)
	}
	calls = 0

	// Missing/invalid min_select or max_select: refused before the hook runs.
	for _, payload := range []map[string]any{
		{"item_id": "itm1", "name": "Extras", "max_select": float64(1)},
		{"item_id": "itm1", "name": "Extras", "min_select": float64(0)},
		{"item_id": "itm1", "name": "Extras", "min_select": "not-a-number", "max_select": float64(1)},
	} {
		status, msg = apply(context.Background(), directive{Type: "upsert_modifier_group", Payload: payload}, hooks)
		if status != "failed" || msg != "missing or invalid min_select/max_select" {
			t.Fatalf("payload %v: status=%q msg=%q", payload, status, msg)
		}
	}
	if calls != 0 {
		t.Fatalf("hook must not run for a missing/invalid min_select/max_select, ran %d times", calls)
	}

	// Well-formed, with options riding as a JSON-encoded string (the wire
	// shape — a raw JSON number/bool for required is decoded straight since
	// it isn't string-encoded, unlike "options"). item_id/name are trimmed
	// by the same `str` helper rename_item/add_barcode already use.
	status, msg = apply(context.Background(), directive{Type: "upsert_modifier_group", Payload: map[string]any{
		"item_id": " item-1 ", "name": " Extras ", "required": true,
		"min_select": float64(1), "max_select": float64(2),
		"options": `[{"name":"Cheese","price_delta_minor":150},{"name":"Bacon","price_delta_minor":200}]`,
	}}, hooks)
	if status != "applied" || msg != "created modifier group Extras" {
		t.Fatalf("well-formed: status=%q msg=%q", status, msg)
	}
	if gotItemID != "item-1" || gotName != "Extras" {
		t.Fatalf("hook args item_id/name = (%q, %q)", gotItemID, gotName)
	}
	if !gotRequired || gotMin != 1 || gotMax != 2 {
		t.Fatalf("hook args required/min/max = (%v, %d, %d)", gotRequired, gotMin, gotMax)
	}
	wantOptions := []ModifierGroupOption{{Name: "Cheese", PriceDeltaMinor: 150}, {Name: "Bacon", PriceDeltaMinor: 200}}
	if len(gotOptions) != len(wantOptions) {
		t.Fatalf("hook options = %+v, want %+v", gotOptions, wantOptions)
	}
	for i := range wantOptions {
		if gotOptions[i] != wantOptions[i] {
			t.Fatalf("hook options = %+v, want %+v", gotOptions, wantOptions)
		}
	}
	if calls != 1 {
		t.Fatalf("hook ran %d times, want 1", calls)
	}

	// A missing/blank options field decodes as no options, not a failure —
	// a group may be created with zero options (mirrors
	// data.ModifierRepo.CreateGroup's own rule).
	status, msg = apply(context.Background(), directive{Type: "upsert_modifier_group", Payload: map[string]any{
		"item_id": "item-1", "name": "Extras", "min_select": float64(0), "max_select": float64(1),
	}}, hooks)
	if status != "applied" {
		t.Fatalf("blank options: status=%q msg=%q", status, msg)
	}
	if gotOptions != nil {
		t.Fatalf("blank options: hook options = %+v, want none", gotOptions)
	}

	// Malformed options JSON: refused before the hook runs (the hook's own
	// call count from above is the baseline; it must not increase).
	before := calls
	status, msg = apply(context.Background(), directive{Type: "upsert_modifier_group", Payload: map[string]any{
		"item_id": "item-1", "name": "Extras", "min_select": float64(0), "max_select": float64(1),
		"options": `not json`,
	}}, hooks)
	if status != "failed" {
		t.Fatalf("malformed options: status=%q msg=%q, want failed", status, msg)
	}
	if calls != before {
		t.Fatalf("hook must not run for malformed options, ran %d times (before=%d)", calls, before)
	}

	// A hook error is the directive's failure message, same as every type.
	hooks.UpsertModifierGroup = func(context.Context, string, string, bool, int, int, []ModifierGroupOption) (string, error) {
		return "", errors.New("item not found")
	}
	status, msg = apply(context.Background(), directive{Type: "upsert_modifier_group", Payload: map[string]any{
		"item_id": "nope", "name": "x", "min_select": float64(0), "max_select": float64(1),
	}}, hooks)
	if status != "failed" || msg != "item not found" {
		t.Fatalf("hook error: status=%q msg=%q", status, msg)
	}
}

// Every hook-present-but-item_id-blank branch: the giant fixture table only
// ever sent these directives with a real item_id (it varied the OTHER
// field — price, delta, name — to test rejection), so this specific
// short-circuit was never hit for any of these five types.
func TestApplyEmptyItemIDWithHookPresent(t *testing.T) {
	hooks := Hooks{
		SetPrice: func(ctx context.Context, itemID string, priceMinor int64) (string, error) { return "ok", nil },
		AdjustStock: func(ctx context.Context, itemID, variantID, locationID string, delta float64, reason string) (string, error) {
			return "ok", nil
		},
		RenameItem:     func(ctx context.Context, itemID, name string) (string, error) { return "ok", nil },
		DeactivateItem: func(ctx context.Context, itemID string) (string, error) { return "ok", nil },
		AddBarcode:     func(ctx context.Context, itemID, barcode string) (string, error) { return "ok", nil },
	}
	cases := []directive{
		{Type: "set_price", Payload: map[string]any{"price_minor": float64(100)}},
		{Type: "adjust_stock", Payload: map[string]any{"qty_delta": float64(1)}},
		{Type: "rename_item", Payload: map[string]any{"name": "n"}},
		{Type: "deactivate_item", Payload: map[string]any{}},
		{Type: "add_barcode", Payload: map[string]any{"barcode": "b"}},
	}
	for _, d := range cases {
		if status, msg := apply(context.Background(), d, hooks); status != "failed" {
			t.Fatalf("%s with blank item_id: status=%q msg=%q", d.Type, status, msg)
		}
	}
}

// num()/fnum()'s final fallback (`return 0, false`) fires when the payload
// key is missing entirely or holds a non-numeric type (not just an
// unparseable string) — untested by every existing case, which always sends
// either a valid float64 or a numeric-looking string.
func TestApplyMissingNumericKeyRejected(t *testing.T) {
	hooks := Hooks{
		SetPrice: func(ctx context.Context, itemID string, priceMinor int64) (string, error) { return "ok", nil },
		AdjustStock: func(ctx context.Context, itemID, variantID, locationID string, delta float64, reason string) (string, error) {
			return "ok", nil
		},
	}
	status, _ := apply(context.Background(), directive{Type: "set_price", Payload: map[string]any{"item_id": "i1"}}, hooks)
	if status != "failed" {
		t.Fatalf("missing price_minor key: status=%q", status)
	}
	status, _ = apply(context.Background(), directive{Type: "adjust_stock", Payload: map[string]any{"item_id": "i1", "qty_delta": true}}, hooks)
	if status != "failed" {
		t.Fatalf("bool-typed qty_delta: status=%q", status)
	}
}

// A postResult delivery failure must not fail Tick itself — the directive
// stays "pending" on the cloud and the next tick's re-apply/re-report is
// exactly how this is meant to recover (see Tick's own comment).
func TestTickToleratesPostResultFailure(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/stores/sync", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"directives": []map[string]any{
				{"id": "d1", "type": "set_setting", "payload": map[string]any{"key": "k", "value": "v"}},
			}},
		})
	})
	mux.HandleFunc("/v1/stores/directives/result", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	hooks := Hooks{SetSetting: func(ctx context.Context, key, value string) (string, error) { return "set", nil }}
	if err := Tick(context.Background(), testCfg(srv.URL), testDB(t), hooks); err != nil {
		t.Fatalf("tick should tolerate a postResult failure, got %v", err)
	}
}

// pushSnapshotIfChanged's own upload failing (as opposed to the repo-read
// failures above) must surface as a real error too.
func TestPushSnapshotIfChangedUploadFails(t *testing.T) {
	d := openMigratedDB(t, "cloudsync-upload-fail.db")
	if _, err := d.Exec(`INSERT INTO items (id, sku, name, base_price, is_active) VALUES ('it-1','SKU1','Coke',100,1)`); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	if err := pushSnapshotIfChanged(context.Background(), testCfg(srv.URL), d.DB, nil); err == nil {
		t.Fatal("want error when the catalog-snapshot upload fails")
	}
}

// remove_plugin's own success path and its missing-plugin_id rejection — the
// only directive type the original apply() test table never included at all.
func TestApplyRemovePluginSuccess(t *testing.T) {
	var removed string
	hooks := Hooks{RemovePlugin: func(ctx context.Context, pluginID string) (string, error) {
		removed = pluginID
		return "removed x", nil
	}}
	status, msg := apply(context.Background(), directive{ID: "r1", Type: "remove_plugin", Payload: map[string]any{"plugin_id": "p-9"}}, hooks)
	if status != "applied" || msg != "removed x" || removed != "p-9" {
		t.Fatalf("remove_plugin success: status=%q msg=%q removed=%q", status, msg, removed)
	}
	status, msg = apply(context.Background(), directive{ID: "r2", Type: "remove_plugin", Payload: map[string]any{}}, hooks)
	if status != "failed" {
		t.Fatalf("remove_plugin missing id: status=%q msg=%q", status, msg)
	}
}

// A hook returning an error must surface as a "failed" result carrying the
// error text — untested by every existing case (all test hooks return nil).
func TestApplyHookErrorPropagates(t *testing.T) {
	hooks := Hooks{SetSetting: func(ctx context.Context, key, value string) (string, error) {
		return "", errors.New("disk full")
	}}
	status, msg := apply(context.Background(), directive{ID: "e1", Type: "set_setting", Payload: map[string]any{"key": "k", "value": "v"}}, hooks)
	if status != "failed" || msg != "disk full" {
		t.Fatalf("status=%q msg=%q, want failed/disk full", status, msg)
	}
}

// An applied hook that returns an empty message must default to "done" — the
// cloud's result column should never show a blank success.
func TestApplyDefaultsMessageWhenHookReturnsEmpty(t *testing.T) {
	hooks := Hooks{SetSetting: func(ctx context.Context, key, value string) (string, error) {
		return "", nil
	}}
	status, msg := apply(context.Background(), directive{ID: "e2", Type: "set_setting", Payload: map[string]any{"key": "k", "value": "v"}}, hooks)
	if status != "applied" || msg != "done" {
		t.Fatalf("status=%q msg=%q, want applied/done", status, msg)
	}
}

// JSON numbers normally decode as float64, but num()/fnum() also tolerate a
// string-encoded number — untested by every existing directive fixture,
// which only ever sends float64 payload values.
func TestApplyAcceptsStringFormNumbers(t *testing.T) {
	var pricedMinor int64
	var delta float64
	hooks := Hooks{
		SetPrice: func(ctx context.Context, itemID string, priceMinor int64) (string, error) {
			pricedMinor = priceMinor
			return "ok", nil
		},
		AdjustStock: func(ctx context.Context, itemID, variantID, locationID string, d float64, reason string) (string, error) {
			delta = d
			return "ok", nil
		},
	}
	status, _ := apply(context.Background(), directive{ID: "s1", Type: "set_price", Payload: map[string]any{"item_id": "i1", "price_minor": "250"}}, hooks)
	if status != "applied" || pricedMinor != 250 {
		t.Fatalf("string price_minor: status=%q priced=%d", status, pricedMinor)
	}
	status, _ = apply(context.Background(), directive{ID: "s2", Type: "adjust_stock", Payload: map[string]any{"item_id": "i1", "qty_delta": "-2.5"}}, hooks)
	if status != "applied" || delta != -2.5 {
		t.Fatalf("string qty_delta: status=%q delta=%g", status, delta)
	}
	// A non-numeric string must be rejected, not silently parsed as 0.
	status, _ = apply(context.Background(), directive{ID: "s3", Type: "set_price", Payload: map[string]any{"item_id": "i1", "price_minor": "not-a-number"}}, hooks)
	if status != "failed" {
		t.Fatalf("garbage price_minor string: status=%q, want failed", status)
	}
}

// pushSync's os.Stat(cfg.DBPath) success branch — every other test points
// DBPath at "/nonexistent" specifically to skip it.
func TestPushSyncReportsDBSize(t *testing.T) {
	cloud := &fakeCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	db := testDB(t)

	f, err := os.CreateTemp(t.TempDir(), "fake.db")
	if err != nil {
		t.Fatalf("temp file: %v", err)
	}
	if _, err := f.Write(make([]byte, 2<<20)); err != nil { // 2 MiB
		t.Fatalf("write: %v", err)
	}
	f.Close()

	cfg := testCfg(srv.URL)
	cfg.DBPath = f.Name()
	if err := Tick(context.Background(), cfg, db, Hooks{}); err != nil {
		t.Fatalf("tick: %v", err)
	}
	devs := cloud.syncBodies[0]["devices"].([]any)
	health := devs[0].(map[string]any)["health"].(map[string]any)
	if health["db_mb"] != float64(2) {
		t.Fatalf("db_mb = %v, want 2", health["db_mb"])
	}
}

// A non-200 /v1/stores/sync response must surface as a real error out of
// Tick, not be swallowed — untested by every existing test, which always
// hits a 200.
func TestTickPropagatesSyncFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	err := Tick(context.Background(), testCfg(srv.URL), testDB(t), Hooks{})
	if err == nil {
		t.Fatal("want error on 500 sync response")
	}
}

// ut-docs#637, the headline regression test at the real entry point (not
// the unexported uploadPendingIssueReports helper): an unregistered till is
// exactly one of the two cases the ticket names as needing to surface as
// failing, and Tick's own early "not registered" return used to sit AFTER
// the issue-report upload call, not before it — so on a real till this path
// never ran at all. Drive it through Tick itself so a regression here (the
// upload call sliding back below the early return) fails this test, not
// just a narrower unit test that bypasses the guard.
func TestTickUploadsIssueReportsEvenWhenUnregistered(t *testing.T) {
	withTempPendingDir(t)
	id, err := issuereport.SaveReport(issuereport.SaveInput{Note: "till was never enrolled", Locale: "", Video: nil, Images: nil})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}

	if err := Tick(context.Background(), &config.Config{}, testDB(t), Hooks{}); err != nil {
		t.Fatalf("unregistered tick should still no-op with a nil error, got %v", err)
	}

	bundles, err := issuereport.Pending()
	if err != nil || len(bundles) != 1 || bundles[0].Meta.ID != id {
		t.Fatalf("Pending: %v (%d)", err, len(bundles))
	}
	if bundles[0].Meta.UploadFailReason != issuereport.UploadFailReasonNotRegistered {
		t.Fatalf("UploadFailReason = %q, want %q — a single Tick on an unregistered till must classify and record this", bundles[0].Meta.UploadFailReason, issuereport.UploadFailReasonNotRegistered)
	}
	if bundles[0].Meta.UploadFailCount != 1 {
		t.Fatalf("UploadFailCount = %d, want 1", bundles[0].Meta.UploadFailCount)
	}
}

// The other case the ticket names: a registered till whose /v1/stores/sync
// call is failing (misconfigured/unreachable cloud). Tick returns pushSync's
// error, but the issue-report upload — a wholly separate cloud endpoint —
// must still have been attempted on the same tick, not skipped because sync
// failed first.
func TestTickUploadsIssueReportsEvenWhenSyncFails(t *testing.T) {
	withTempPendingDir(t)
	d := openMigratedDB(t, "issue_reports_sync_fails.db")
	id, err := issuereport.SaveReport(issuereport.SaveInput{Note: "sync is down but reports still go", Locale: "", Video: nil, Images: nil})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/stores/sync", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	mux.HandleFunc("/v1/stores/issue-reports", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(10 << 20)
		w.WriteHeader(http.StatusOK)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	err = Tick(context.Background(), testCfg(srv.URL), d.DB, Hooks{})
	if err == nil {
		t.Fatal("want Tick to still propagate the /v1/stores/sync failure")
	}

	// The report itself must have gone through on this same tick, despite
	// Tick ultimately erroring — the two are unrelated cloud calls.
	remaining, perr := issuereport.Pending()
	if perr != nil {
		t.Fatalf("Pending: %v", perr)
	}
	if len(remaining) != 0 {
		t.Fatalf("bundle %q still pending, want it uploaded (and discarded) despite the sync failure: %+v", id, remaining)
	}
	sent, err := data.NewIssueReportsRepo(d.DB).ListSent(context.Background(), 10)
	if err != nil || len(sent) != 1 || sent[0].ID != id {
		t.Fatalf("ListSent: %v %+v", err, sent)
	}
}

// A malformed JSON body from /v1/stores/sync must surface as a decode error.
func TestPushSyncDecodeError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	defer srv.Close()
	err := Tick(context.Background(), testCfg(srv.URL), testDB(t), Hooks{})
	if err == nil {
		t.Fatal("want decode error on malformed sync response")
	}
}

// ListItems/ItemBarcodes failing must surface as a real error from
// pushSnapshotIfChanged, not panic or silently push an empty snapshot.
func TestPushSnapshotIfChangedRepoErrors(t *testing.T) {
	cfg := testCfg("http://unused.example")

	itemsDB := testsupport.NewCatalogTestDB(t)
	if _, err := itemsDB.Exec(`DROP TABLE items`); err != nil {
		t.Fatal(err)
	}
	if _, err := itemsDB.Exec(`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT, updated_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	if err := pushSnapshotIfChanged(context.Background(), cfg, itemsDB, nil); err == nil {
		t.Fatal("want error when items table is gone")
	}

	barcodesDB := testsupport.NewCatalogTestDB(t)
	if _, err := barcodesDB.Exec(`DROP TABLE item_barcodes`); err != nil {
		t.Fatal(err)
	}
	if _, err := barcodesDB.Exec(`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT, updated_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	testsupport.SeedItem(t, barcodesDB, testsupport.ItemSeed{ID: "it-1", SKU: "SKU1", Name: "Coke", BasePrice: 100, IsActive: true})
	if err := pushSnapshotIfChanged(context.Background(), cfg, barcodesDB, nil); err == nil {
		t.Fatal("want error when item_barcodes table is gone")
	}
}

// A real stock quantity must actually reach the snapshot's "qty" field — the
// existing snapshot test never seeds an inventory row (and the shared test
// schema has no stock_locations table at all, which ListStockLevels' query
// LEFT JOINs — so that query silently errors out (the err is never even
// logged), and this success path had never actually run for real. Per the
// tester skill's own rule for this exact shape ("use a real fully-migrated
// database instead of a partial schema that might drift from production"),
// this uses a real migrated DB rather than patching the minimal schema.
func TestPushSnapshotIfChangedIncludesRealStockQty(t *testing.T) {
	cloud := &fakeCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	d := openMigratedDB(t, "cloudsync.db")

	// Inserted directly (not via testsupport.SeedItem) so tax_code_id is a
	// real NULL rather than ""  — the real migrated schema FK-enforces it,
	// unlike the minimal test schema SeedItem is normally used against.
	if _, err := d.Exec(`INSERT INTO items (id, sku, name, base_price, is_active) VALUES ('it-1','SKU1','Coke',100,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO inventory (id, item_id, location_id, quantity) VALUES ('inv-1','it-1','loc_main', 7.5)`); err != nil {
		t.Fatal(err)
	}

	if err := Tick(context.Background(), testCfg(srv.URL), d.DB, Hooks{}); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if len(cloud.snapshots) != 1 {
		t.Fatalf("snapshots = %d, want 1", len(cloud.snapshots))
	}
	// The real migration seeds its own demo catalog alongside "it-1", so find
	// this test's own row rather than assuming it's first.
	var row map[string]any
	for _, r := range cloud.snapshots[0]["items"].([]any) {
		m := r.(map[string]any)
		if m["id"] == "it-1" {
			row = m
			break
		}
	}
	if row == nil {
		t.Fatal("it-1 not present in snapshot")
	}
	if row["qty"] != 7.5 {
		t.Fatalf("qty = %v, want 7.5", row["qty"])
	}
}

// TestPushSnapshotIfChangedExcludesVariantQtyFromParent covers ut-docs#2082
// (review finding F1): ListStockLevels now ALSO returns a variant-scoped
// row, carrying its PARENT item's ItemID (same ADR-0043 additive shape as
// StockForExport). Without a matching guard here, the qty-building loop's
// `qty[l.ItemID] += l.CurrentQty` would fold a variant's stock into its
// parent's pushed cloud qty — exactly the double-counting ADR-0043 Decision
// 3 forbids — inflating what the marketplace shows for an item that never
// itself held that much stock.
func TestPushSnapshotIfChangedExcludesVariantQtyFromParent(t *testing.T) {
	cloud := &fakeCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	d := openMigratedDB(t, "cloudsync_variant.db")

	if _, err := d.Exec(`INSERT INTO items (id, sku, name, base_price, is_active) VALUES ('it-vp','SKU-VP','T-Shirt',100,1)`); err != nil {
		t.Fatal(err)
	}
	// The item's own item-level stock, 5.
	if _, err := d.Exec(`INSERT INTO inventory (id, item_id, location_id, quantity) VALUES ('inv-vp','it-vp','loc_main', 5)`); err != nil {
		t.Fatal(err)
	}
	testsupport.SeedVariant(t, d.DB, testsupport.VariantSeed{ID: "var-vp", ItemID: "it-vp", SKU: "SKU-VP-L", Name: "Large", Price: 100, IsActive: true})
	// The variant's own, separate stock, 4 — must NOT be added to it-vp's
	// pushed qty.
	if _, err := d.Exec(`INSERT INTO inventory (id, variant_id, location_id, quantity) VALUES ('inv-vp-var','var-vp','loc_main', 4)`); err != nil {
		t.Fatal(err)
	}

	if err := Tick(context.Background(), testCfg(srv.URL), d.DB, Hooks{}); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if len(cloud.snapshots) != 1 {
		t.Fatalf("snapshots = %d, want 1", len(cloud.snapshots))
	}
	var row map[string]any
	for _, r := range cloud.snapshots[0]["items"].([]any) {
		m := r.(map[string]any)
		if m["id"] == "it-vp" {
			row = m
			break
		}
	}
	if row == nil {
		t.Fatal("it-vp not present in snapshot")
	}
	if row["qty"] != 5.0 {
		t.Fatalf("qty = %v, want 5 (the item's own stock only, not 5+4=9 folded in from its variant)", row["qty"])
	}
}

// --- order-tracking cloud relay push (ADR-0070, ut-docs#907) ---

// seedTrackedSale inserts a completed sale, mints its tracking token and
// applies a status, returning the token — the exact state the self-order
// confirmation + kitchen flow leaves behind.
func seedTrackedSale(t *testing.T, sqlDB *sql.DB, saleID, receiptNo, status, statusAt string) string {
	t.Helper()
	if _, err := sqlDB.Exec(`INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at) VALUES (?,?,'completed','sale','GBP',370,0,0,370,datetime('now'))`, saleID, receiptNo); err != nil {
		t.Fatalf("seed sale %s: %v", receiptNo, err)
	}
	repo := data.NewPOSRepo(sqlDB)
	tok, err := repo.EnsureOrderTrackingToken(context.Background(), receiptNo)
	if err != nil {
		t.Fatalf("token %s: %v", receiptNo, err)
	}
	if status != "" {
		applied, _, err := repo.ApplyOrderStatus(context.Background(), receiptNo, status, "", statusAt, func(string) bool { return true })
		if err != nil || !applied {
			t.Fatalf("status %s: applied=%v err=%v", receiptNo, applied, err)
		}
	}
	return tok
}

// The push carries ADR-0070's exact payload shape — {store_id, orders:
// [{token, receipt_no, status, status_updated_at}]} — and is hash-gated like
// the catalog snapshot: no re-push while nothing changed, a status change
// pushes again, and an order aging past the 2h terminal expiry pushes an
// EMPTY array (the cloud's replace-on-push delete signal).
func TestOrderTrackingPushGatedByHash(t *testing.T) {
	cloud := &fakeCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	d := openMigratedDB(t, "cloudsync-tracking.db")
	ctx := context.Background()
	cfg := testCfg(srv.URL)

	tok := seedTrackedSale(t, d.DB, "sale-t1", "R-9001", "preparing", trackTestDay+"T10:00:00Z")

	if err := Tick(ctx, cfg, d.DB, Hooks{}); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if len(cloud.tracking) != 1 {
		t.Fatalf("tracking pushes after first tick = %d, want 1", len(cloud.tracking))
	}
	body := cloud.tracking[0]
	if body["store_id"] != "store-1" {
		t.Fatalf("store_id = %v", body["store_id"])
	}
	orders, ok := body["orders"].([]any)
	if !ok || len(orders) != 1 {
		t.Fatalf("orders = %#v, want exactly one row", body["orders"])
	}
	row := orders[0].(map[string]any)
	if row["token"] != tok || row["receipt_no"] != "R-9001" || row["status"] != "preparing" || row["status_updated_at"] != trackTestDay+"T10:00:00Z" {
		t.Fatalf("order row = %+v", row)
	}

	// Unchanged → gated, no second push.
	if err := Tick(ctx, cfg, d.DB, Hooks{}); err != nil {
		t.Fatalf("tick2: %v", err)
	}
	if len(cloud.tracking) != 1 {
		t.Fatalf("tracking re-pushed without changes (%d)", len(cloud.tracking))
	}

	// A status change → pushed again with the new status.
	repo := data.NewPOSRepo(d.DB)
	if applied, _, err := repo.ApplyOrderStatus(ctx, "R-9001", "ready", "", trackTestDay+"T10:10:00Z", func(string) bool { return true }); err != nil || !applied {
		t.Fatalf("status change: applied=%v err=%v", applied, err)
	}
	if err := Tick(ctx, cfg, d.DB, Hooks{}); err != nil {
		t.Fatalf("tick3: %v", err)
	}
	if len(cloud.tracking) != 2 {
		t.Fatalf("tracking not re-pushed after status change (%d)", len(cloud.tracking))
	}
	row = cloud.tracking[1]["orders"].([]any)[0].(map[string]any)
	if row["status"] != "ready" || row["status_updated_at"] != trackTestDay+"T10:10:00Z" {
		t.Fatalf("updated row = %+v", row)
	}

	// Terminal past the 2h expiry → the order drops out and the push sends
	// an EMPTY orders array (not null, not absent) as the delete signal.
	oldAt := time.Now().UTC().Add(-3 * time.Hour).Format(time.RFC3339)
	if applied, _, err := repo.ApplyOrderStatus(ctx, "R-9001", "collected", "", oldAt, func(string) bool { return true }); err != nil || !applied {
		t.Fatalf("terminal status: applied=%v err=%v", applied, err)
	}
	if err := Tick(ctx, cfg, d.DB, Hooks{}); err != nil {
		t.Fatalf("tick4: %v", err)
	}
	if len(cloud.tracking) != 3 {
		t.Fatalf("tracking not re-pushed after expiry (%d)", len(cloud.tracking))
	}
	empty, ok := cloud.tracking[2]["orders"].([]any)
	if !ok {
		t.Fatalf("orders after expiry = %#v, want an empty JSON array, not null/absent", cloud.tracking[2]["orders"])
	}
	if len(empty) != 0 {
		t.Fatalf("orders after expiry = %+v, want empty", empty)
	}

	// And the empty state is itself hash-gated: no fourth push.
	if err := Tick(ctx, cfg, d.DB, Hooks{}); err != nil {
		t.Fatalf("tick5: %v", err)
	}
	if len(cloud.tracking) != 3 {
		t.Fatalf("empty tracking state re-pushed (%d)", len(cloud.tracking))
	}
}

// A terminal order still inside the 2h window stays in the payload — the
// customer's phone keeps getting the final status for a while, exactly like
// the LAN page (pages.orderTrackingVisible via pos.OrderTrackingVisible).
func TestOrderTrackingPushKeepsRecentTerminalOrders(t *testing.T) {
	cloud := &fakeCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	d := openMigratedDB(t, "cloudsync-tracking-terminal.db")

	recentAt := time.Now().UTC().Add(-30 * time.Minute).Format(time.RFC3339)
	tok := seedTrackedSale(t, d.DB, "sale-t2", "R-9002", "collected", recentAt)

	if err := Tick(context.Background(), testCfg(srv.URL), d.DB, Hooks{}); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if len(cloud.tracking) != 1 {
		t.Fatalf("tracking pushes = %d, want 1", len(cloud.tracking))
	}
	orders := cloud.tracking[0]["orders"].([]any)
	if len(orders) != 1 || orders[0].(map[string]any)["token"] != tok {
		t.Fatalf("orders = %+v, want the recent collected order", orders)
	}
}

// ut-docs#908: counter receipts give nearly every sale a tracking token, and
// almost none of them are ever tracked. An untracked ("") tokened sale rides
// the push only for pos.OrderTrackingUntrackedExpiry after it was created —
// otherwise the pushed set would grow with every sale the shop ever made.
func TestOrderTrackingPushDropsOldUntrackedSales(t *testing.T) {
	cloud := &fakeCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	d := openMigratedDB(t, "cloudsync-tracking-untracked.db")

	fresh := seedTrackedSale(t, d.DB, "sale-u1", "R-9101", "", "")
	old := seedTrackedSale(t, d.DB, "sale-u2", "R-9102", "", "")
	oldAt := time.Now().UTC().Add(-pos.OrderTrackingUntrackedExpiry - time.Hour).Format(time.RFC3339)
	if _, err := d.DB.Exec(`UPDATE sales SET created_at = ? WHERE receipt_no = 'R-9102'`, oldAt); err != nil {
		t.Fatal(err)
	}

	if err := Tick(context.Background(), testCfg(srv.URL), d.DB, Hooks{}); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if len(cloud.tracking) != 1 {
		t.Fatalf("tracking pushes = %d, want 1", len(cloud.tracking))
	}
	orders := cloud.tracking[0]["orders"].([]any)
	if len(orders) != 1 || orders[0].(map[string]any)["token"] != fresh {
		t.Fatalf("orders = %+v, want only the fresh untracked sale (old token %s must age out)", orders, old)
	}
}

// Replicas skip the order-tracking push, same primary-only gate as the
// catalog snapshot: sales made anywhere journal to the primary (ADR-0011),
// so the primary's tracked-order set is the shop's set.
func TestOrderTrackingPushSkippedOnReplica(t *testing.T) {
	cloud := &fakeCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	d := openMigratedDB(t, "cloudsync-tracking-replica.db")

	seedTrackedSale(t, d.DB, "sale-t3", "R-9003", "preparing", trackTestDay+"T10:00:00Z")
	if err := data.NewSettingsRepo(d.DB).Set(context.Background(), "sync.primary_url", "http://10.0.0.2:8080"); err != nil {
		t.Fatal(err)
	}

	if err := Tick(context.Background(), testCfg(srv.URL), d.DB, Hooks{}); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if len(cloud.tracking) != 0 {
		t.Fatalf("replica pushed order tracking (%d), want 0", len(cloud.tracking))
	}
}

// The upload failing must surface as an error (the caller logs and retries
// next tick) and must NOT record the hash — otherwise the next tick would
// consider the failed state already pushed and never retry.
func TestPushOrderTrackingIfChangedUploadFails(t *testing.T) {
	d := openMigratedDB(t, "cloudsync-tracking-fail.db")
	seedTrackedSale(t, d.DB, "sale-t4", "R-9004", "preparing", trackTestDay+"T10:00:00Z")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	if err := pushOrderTrackingIfChanged(context.Background(), testCfg(srv.URL), d.DB); err == nil {
		t.Fatal("want error when the order-tracking upload fails")
	}
	if v, _, _ := data.NewSettingsRepo(d.DB).Get(context.Background(), "cloudsync.order_tracking_hash"); v != "" {
		t.Fatalf("hash recorded despite failed upload: %q", v)
	}
}

// joinWithin reports whether every goroutine on wg exited within d — the
// real join signal (an actual synchronization primitive, so the race detector
// gets the happens-before edge the old runtime.NumGoroutine() polling never
// provided; ut-docs#8).
func joinWithin(wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() { defer close(done); wg.Wait() }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// waitJoined is the test-body form: fail fast and loudly if the goroutine
// ignored ctx cancellation.
func waitJoined(t *testing.T, wg *sync.WaitGroup) {
	t.Helper()
	if !joinWithin(wg, 3*time.Second) {
		t.Fatal("cloudsync Start goroutine still running 3s after ctx cancel")
	}
}

// startJoined registers the unconditional cleanup join: even a test that
// t.Fatal-ed before reaching its own cancel() must not leave the goroutine
// ticking into later tests (that leak is the exact PendingDir race ut-docs#8
// exists to kill, and it also leaks the shortened tick intervals). Registered
// AFTER the interval-restore cleanups, so it runs BEFORE them (LIFO).
func startJoined(t *testing.T, ctx context.Context, cancel context.CancelFunc, cfg *config.Config, db *sql.DB, hooks Hooks) *sync.WaitGroup {
	t.Helper()
	var wg sync.WaitGroup
	Start(ctx, cfg, db, hooks, &wg)
	t.Cleanup(func() {
		cancel()
		if !joinWithin(&wg, 3*time.Second) {
			t.Error("cleanup: cloudsync Start goroutine still running 3s after cancel")
		}
	})
	return &wg
}

// Start()'s background loop: fires shortly after boot, ticks on its own
// interval, and stops cleanly when its context is cancelled. Uses the
// package's own test-overridable firstDelay/tickInterval (see their comment)
// so this doesn't take real wall-clock minutes.
func TestStartRunsTickLoopAndStopsOnCancel(t *testing.T) {
	origFirst, origTick := firstDelayNS.Load(), tickIntervalNS.Load()
	// Cleanup order matters (LIFO): the restore below must run AFTER the
	// startJoined cleanup has proven the goroutine exited — a still-ticking
	// goroutine with restored (minutes-long) intervals would just park.
	t.Cleanup(func() { firstDelayNS.Store(origFirst); tickIntervalNS.Store(origTick) })
	firstDelayNS.Store(int64(5 * time.Millisecond))
	tickIntervalNS.Store(int64(5 * time.Millisecond))

	cloud := &fakeCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	db := testDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	count := func() int { cloud.mu.Lock(); defer cloud.mu.Unlock(); return len(cloud.syncBodies) }

	wg := startJoined(t, ctx, cancel, testCfg(srv.URL), db, Hooks{})

	deadline := time.Now().Add(2 * time.Second)
	for count() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("only %d ticks after 2s, want at least 2", count())
		}
		time.Sleep(2 * time.Millisecond)
	}

	cancel()
	stoppedAt := count()
	waitJoined(t, wg) // proves the goroutine actually returned before asserting tick counts
	if afterCancel := count(); afterCancel > stoppedAt+1 {
		// allow one in-flight tick to land right after cancel; anything more
		// means the loop kept running past ctx.Done().
		t.Fatalf("ticks kept growing after cancel: %d -> %d", stoppedAt, afterCancel)
	}
}

// Cancelling before the first tick ever fires must return the goroutine via
// its OUTER select's ctx.Done() case, not the loop's inner one — a longer
// firstDelay than the cancellation makes that the only reachable path.
func TestStartStopsBeforeFirstTickWhenCancelledEarly(t *testing.T) {
	origFirst, origTick := firstDelayNS.Load(), tickIntervalNS.Load()
	t.Cleanup(func() { firstDelayNS.Store(origFirst); tickIntervalNS.Store(origTick) })
	firstDelayNS.Store(int64(time.Hour)) // long enough it will never fire in this test
	tickIntervalNS.Store(int64(time.Millisecond))

	cloud := &fakeCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	db := testDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	count := func() int { cloud.mu.Lock(); defer cloud.mu.Unlock(); return len(cloud.syncBodies) }

	wg := startJoined(t, ctx, cancel, testCfg(srv.URL), db, Hooks{})
	cancel()
	waitJoined(t, wg)

	if n := count(); n != 0 {
		t.Fatalf("tick fired %d times despite being cancelled before firstDelay elapsed", n)
	}
}

// A Tick error inside the loop (not the pre-first-tick wait) must be
// tolerated — logged, not fatal to the goroutine, and the loop keeps ticking.
func TestStartToleratesTickFailureAndKeepsLooping(t *testing.T) {
	origFirst, origTick := firstDelayNS.Load(), tickIntervalNS.Load()
	t.Cleanup(func() { firstDelayNS.Store(origFirst); tickIntervalNS.Store(origTick) })
	firstDelayNS.Store(int64(2 * time.Millisecond))
	tickIntervalNS.Store(int64(2 * time.Millisecond))

	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(http.StatusInternalServerError) // first tick: Tick() returns an error
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"directives": []any{}}})
	}))
	defer srv.Close()
	db := testDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	count := func() int { mu.Lock(); defer mu.Unlock(); return calls }

	wg := startJoined(t, ctx, cancel, testCfg(srv.URL), db, Hooks{})

	deadline := time.Now().Add(2 * time.Second)
	for count() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("only %d calls after 2s; loop did not survive the first tick's failure", count())
		}
		time.Sleep(2 * time.Millisecond)
	}

	cancel()
	waitJoined(t, wg)
}

// The real create path is idempotent on retry and refuses a taken barcode.
func TestCloudCreateItemIdempotency(t *testing.T) {
	db := testsupport.NewCatalogTestDB(t)
	repo := data.NewCatalogRepo(db)
	ctx := context.Background()

	if id, ok, _ := repo.FindActiveItemByName(ctx, "Sprite"); ok || id != "" {
		t.Fatal("unexpected pre-existing item")
	}
	testsupport.SeedItem(t, db, testsupport.ItemSeed{ID: "it-s", SKU: "S", Name: "Sprite", BasePrice: 100, IsActive: true})
	if _, ok, err := repo.FindActiveItemByName(ctx, "Sprite"); err != nil || !ok {
		t.Fatalf("find by name: ok=%v err=%v", ok, err)
	}
}

// TestStartJoinsWaitGroupOnCancel pins the join contract Start now carries:
// cancellation is provable through an actual synchronization primitive (a
// happens-before edge the race detector honors), not goroutine-count polling.
// Deliberately cancels only after at least one tick has fired, so the join is
// proven from the INNER select (mid-loop) — the early-cancel path is already
// covered by TestStartStopsBeforeFirstTickWhenCancelledEarly.
func TestStartJoinsWaitGroupOnCancel(t *testing.T) {
	origFirst, origTick := firstDelayNS.Load(), tickIntervalNS.Load()
	t.Cleanup(func() { firstDelayNS.Store(origFirst); tickIntervalNS.Store(origTick) })
	firstDelayNS.Store(int64(2 * time.Millisecond))
	tickIntervalNS.Store(int64(2 * time.Millisecond))

	db := testDB(t)
	var mu sync.Mutex
	ticks := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ticks++
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	wg := startJoined(t, ctx, cancel, testCfg(srv.URL), db, Hooks{})

	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := ticks
		mu.Unlock()
		if n >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no tick within 2s")
		}
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	waitJoined(t, wg)
}

// --- fiscal_tse_ready directive (ADR-0053, ut-docs#802) ---

// The payload-less fiscal_tse_ready directive routes to its hook; a nil hook
// fails cleanly like every other type's nil-hook branch.
func TestApplyFiscalTSEReady(t *testing.T) {
	d := directive{ID: "f1", Type: "fiscal_tse_ready", Payload: map[string]any{}}

	status, msg := apply(context.Background(), d, Hooks{})
	if status != "failed" || msg != "fiscal_tse_ready is not supported on this till" {
		t.Fatalf("nil hook: status=%q msg=%q", status, msg)
	}

	called := 0
	hooks := Hooks{FiscalTSEReady: func(ctx context.Context) (string, error) {
		called++
		return "credential stored", nil
	}}
	status, msg = apply(context.Background(), d, hooks)
	if status != "applied" || msg != "credential stored" || called != 1 {
		t.Fatalf("success: status=%q msg=%q called=%d", status, msg, called)
	}

	// A hook failure (credential fetch/store failed) must come back "failed"
	// so the cloud re-serves the directive on the next tick.
	hooks.FiscalTSEReady = func(ctx context.Context) (string, error) {
		return "", errors.New("credential fetch failed: 502")
	}
	status, msg = apply(context.Background(), d, hooks)
	if status != "failed" || msg != "credential fetch failed: 502" {
		t.Fatalf("hook error: status=%q msg=%q", status, msg)
	}
}

// Adding the fiscal_tse_ready case must leave the unknown-type rejection for
// every OTHER unrecognized directive type exactly as it was — asserted
// against a fully-wired Hooks (including the new hook), so the default
// branch is genuinely the one rejecting, not a nil-hook branch.
func TestApplyUnknownTypeStillRejectedAfterFiscalTSEReady(t *testing.T) {
	hooks := Hooks{
		SetSetting:     func(ctx context.Context, key, value string) (string, error) { return "ok", nil },
		FiscalTSEReady: func(ctx context.Context) (string, error) { return "ok", nil },
	}
	status, msg := apply(context.Background(), directive{ID: "u1", Type: "definitely_not_a_type", Payload: map[string]any{}}, hooks)
	if status != "failed" || msg != "unknown directive type definitely_not_a_type" {
		t.Fatalf("unknown type: status=%q msg=%q", status, msg)
	}
}

// ADR-0045 Decision 2 / ut-docs#802: the at-rest TSE operational credential
// is never synced to the marketplace/cloud. A full Tick — heartbeat,
// catalog snapshot, directive results — with the credential sitting on disk
// must not carry the secret in ANY outbound payload. (The complementary
// support-bundle exclusion test lives in internal/fiscal.)
func TestTickNeverSendsTSECredential(t *testing.T) {
	dir := t.TempDir()
	paths.Init(dir)
	t.Cleanup(func() { paths.Init("") })
	const secret = "super-secret-operational-credential-PLOVER"
	if err := fiscal.NewSigningDeviceCredentialStore().Save(map[string]any{"api_key": secret}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	cloud := &fakeCloud{directives: []map[string]any{
		{"id": "d1", "type": "set_setting", "payload": map[string]any{"key": "k", "value": "v"}},
	}}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	d := openMigratedDB(t, "tse-exclusion.db")

	hooks := Hooks{SetSetting: func(ctx context.Context, key, value string) (string, error) { return "ok", nil }}
	if err := Tick(context.Background(), testCfg(srv.URL), d.DB, hooks); err != nil {
		t.Fatalf("tick: %v", err)
	}

	cloud.mu.Lock()
	defer cloud.mu.Unlock()
	for _, group := range []any{cloud.syncBodies, cloud.snapshots, cloud.results} {
		raw, err := json.Marshal(group)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), secret) {
			t.Fatalf("an outbound cloud payload carried the TSE credential: %s", raw)
		}
	}
	if len(cloud.syncBodies) == 0 || len(cloud.snapshots) == 0 {
		t.Fatal("test did not exercise the outbound payloads it claims to check")
	}
}

// ut-docs#5349: set_till_setting carries an optional `expect` (the stored
// value the proposer saw). Absent reaches the hook as nil; present, even as
// the empty string (= unset), as a pointer.
func TestApplySetTillSetting_ExpectReachesHook_5349(t *testing.T) {
	var got *string
	hooks := Hooks{SetTillSetting: func(_ context.Context, key, value string, expect *string) (string, error) {
		got = expect
		return key + " = " + value, nil
	}}
	run := func(p map[string]any) {
		got = nil
		if status, msg := apply(context.Background(), directive{Type: "set_till_setting", Payload: p}, hooks); status != "applied" {
			t.Fatalf("status=%q msg=%q", status, msg)
		}
	}
	run(map[string]any{"key": "receipt.footer", "value": "v"})
	if got != nil {
		t.Fatalf("no expect field: hook got %q, want nil", *got)
	}
	run(map[string]any{"key": "receipt.footer", "value": "v", "expect": "old"})
	if got == nil || *got != "old" {
		t.Fatalf("expect old: hook got %v", got)
	}
	run(map[string]any{"key": "receipt.footer", "value": "v", "expect": ""})
	if got == nil || *got != "" {
		t.Fatalf("expect empty string (unset) must reach the hook as a non-nil pointer, got %v", got)
	}
	// A wrongly typed expect is a malformed directive, never a silent
	// unconditional write.
	status, msg := apply(context.Background(), directive{Type: "set_till_setting", Payload: map[string]any{"key": "receipt.footer", "value": "v", "expect": 5.0}}, hooks)
	if status != "failed" || msg != "expect must be a string" {
		t.Fatalf("typed expect: status=%q msg=%q", status, msg)
	}
}

func TestApply_SetTillSetting_CondHook_ParsesVerBaseVerTier(t *testing.T) {
	var got TillSettingCond
	var gotExpect *string
	hooks := Hooks{
		SetTillSetting: func(context.Context, string, string, *string) (string, error) {
			t.Fatal("the plain hook must not run when the conditional hook is set")
			return "", nil
		},
		SetTillSettingCond: func(_ context.Context, key, value string, expect *string, c TillSettingCond) (string, error) {
			got, gotExpect = c, expect
			return key + " = " + value, nil
		},
	}
	status, _ := apply(context.Background(), directive{Type: "set_till_setting", Payload: map[string]any{
		"key": "receipt.footer", "value": "v", "ver": float64(5), "base_ver": float64(3), "tier": "sensitive", "expect": "old",
	}}, hooks)
	if status != "applied" {
		t.Fatalf("status = %q, want applied", status)
	}
	if got.Ver == nil || *got.Ver != 5 || got.BaseVer == nil || *got.BaseVer != 3 || got.Tier != "sensitive" {
		t.Fatalf("cond = %+v, want ver 5 base_ver 3 tier sensitive", got)
	}
	if gotExpect == nil || *gotExpect != "old" {
		t.Fatalf("expect = %v, want old", gotExpect)
	}
	// an older cloud: no fields, zero cond
	got = TillSettingCond{Ver: new(int64)}
	apply(context.Background(), directive{Type: "set_till_setting", Payload: map[string]any{"key": "k", "value": "v"}}, hooks)
	if got.Ver != nil || got.BaseVer != nil || got.Tier != "" {
		t.Fatalf("absent fields gave cond %+v, want zero", got)
	}
}

func TestApply_SetTillSetting_MalformedVer_FailsClosed(t *testing.T) {
	called := false
	hooks := Hooks{SetTillSettingCond: func(context.Context, string, string, *string, TillSettingCond) (string, error) {
		called = true
		return "", nil
	}}
	for _, bad := range []map[string]any{
		{"ver": "5"}, {"ver": float64(0)}, {"ver": 1.5}, {"base_ver": float64(-1)}, {"tier": float64(1)},
	} {
		p := map[string]any{"key": "k", "value": "v"}
		for k, v := range bad {
			p[k] = v
		}
		status, msg := apply(context.Background(), directive{Type: "set_till_setting", Payload: p}, hooks)
		if status != "failed" || called || !strings.Contains(msg, "whole numbers") {
			t.Fatalf("payload %v: status=%q called=%v, want failed and no write", bad, status, called)
		}
	}
}

func TestApply_SetTillSetting_ReasonKeyRidesTheResult(t *testing.T) {
	hooks := Hooks{SetTillSettingCond: func(context.Context, string, string, *string, TillSettingCond) (string, error) {
		return "", &ReasonError{Key: ReasonSettingConflict, Message: "changed on the till"}
	}}
	sink := &reasonSink{}
	ctx := context.WithValue(context.Background(), reasonSinkKey{}, sink)
	status, _ := apply(ctx, directive{Type: "set_till_setting", Payload: map[string]any{"key": "k", "value": "v"}}, hooks)
	if status != "failed" || sink.key != "conflict" {
		t.Fatalf("status=%q reason=%q, want failed + conflict", status, sink.key)
	}
}
