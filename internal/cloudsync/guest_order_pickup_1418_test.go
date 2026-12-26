package cloudsync

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// ut-docs#1418 (ADR-0285): an order for pickup rides the guest_order
// directive, but a person answers it.

func pickupDirective(id, order string, lines ...map[string]any) map[string]any {
	d := guestDirective(id, order, lines...)
	p := d["payload"].(map[string]any)
	delete(p, "table_token")
	p["kind"], p["quoted_total_minor"], p["expires_at"] = "pickup", 900, time.Now().Add(10*time.Minute).UTC().Format(time.RFC3339)
	p["expires_in_s"] = 600
	return d
}

func TestDecodeGuestOrder_Pickup(t *testing.T) {
	o, refusal := decodeGuestOrder(toDirective(t, pickupDirective("d1", "g1", guestLine("itm-1", 2))))
	if refusal != "" || !o.Pickup || o.QuotedMinor != 900 || time.Until(o.ExpiresAt) < 9*time.Minute || len(o.Lines) != 1 || o.TableToken != "" {
		t.Fatalf("decoded %+v %q", o, refusal)
	}
	for name, change := range map[string]func(map[string]any){
		"no total":       func(p map[string]any) { delete(p, "quoted_total_minor") },
		"negative total": func(p map[string]any) { p["quoted_total_minor"] = -1 },
		"broken total":   func(p map[string]any) { p["quoted_total_minor"] = 1.5 },
		"no time left":   func(p map[string]any) { delete(p, "expires_in_s") },
		"negative time":  func(p map[string]any) { p["expires_in_s"] = -1 },
		"unknown kind":   func(p map[string]any) { p["kind"] = "delivery" },
		"kind not text":  func(p map[string]any) { p["kind"] = 1 },
	} {
		d := pickupDirective("d1", "g1", guestLine("itm-1", 2))
		change(d["payload"].(map[string]any))
		if _, refusal := decodeGuestOrder(toDirective(t, d)); refusal != GuestOrderBadOrder {
			t.Errorf("%s: refusal %q", name, refusal)
		}
	}
}

// Nothing is answered while the order waits; the accepted order's answer
// carries the tracking token and the time.
func TestTick_PickupWaitsForAPerson(t *testing.T) {
	d := pickupDirective("d1", "g1", guestLine("itm-1", 1))
	cloud := &guestCloud{batches: [][]map[string]any{{d}, {d}}}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	db := openMigratedDB(t, "pickup.db").DB
	ctx := context.Background()
	hooks := Hooks{GuestOrder: func(context.Context, GuestOrder) (GuestOrderOutcome, error) {
		return GuestOrderOutcome{Waiting: true}, nil
	}}
	if err := Tick(ctx, testCfg(srv.URL), db, hooks); err != nil {
		t.Fatal(err)
	}
	if got := cloud.snapshot(); len(got) != 0 {
		t.Fatalf("a waiting order was answered: %v", got)
	}
	now := time.Now()
	repo := data.NewOnlineOrdersRepo(db)
	if err := repo.Add(ctx, data.OnlineOrder{ID: "g1", DirectiveID: "d1", LinesJSON: "[]", PreviewJSON: "[]", Currency: "EUR", ExpiresAt: now.Add(time.Minute).UTC().Format(time.RFC3339)}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Accept(ctx, "g1", "", data.OnlineOrderAcceptance{CounterOrderID: "hold-1", DisplayNo: "C-1", TrackingToken: "tok", Currency: "EUR", ReadyAt: "2026-01-01T10:00:00Z", TotalMinor: 900}, now); err != nil { // fixed-date:ok opaque text
		t.Fatal(err)
	}
	if err := Tick(ctx, testCfg(srv.URL), db, hooks); err != nil {
		t.Fatal(err)
	}
	got := cloud.snapshot()
	if len(got) != 1 || got[0]["directive_id"] != "d1" || got[0]["status"] != "applied" {
		t.Fatalf("results = %v", got)
	}
	if obj, _ := got[0]["data"].(map[string]any); obj["display_no"] != "C-1" || obj["tracking_token"] != "tok" || obj["ready_at"] != "2026-01-01T10:00:00Z" {
		t.Fatalf("answer = %v", got[0])
	}
}

// Ten waiting pickups must not hold up a table's order.
func TestTick_WaitingPickupsDoNotBlockTables(t *testing.T) {
	var batch []map[string]any
	for _, id := range []string{"a", "b", "c", "e", "f", "g", "h", "i", "j", "k"} {
		batch = append(batch, pickupDirective("d-"+id, "p-"+id, guestLine("itm-1", 1)))
	}
	cloud := &guestCloud{batches: [][]map[string]any{append(batch, guestDirective("d-t", "t1", guestLine("itm-1", 1)))}}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	hooks := Hooks{GuestOrder: func(_ context.Context, o GuestOrder) (GuestOrderOutcome, error) {
		return GuestOrderOutcome{Waiting: o.Pickup, DisplayNo: "C-1", Currency: "EUR"}, nil
	}}
	if err := Tick(context.Background(), testCfg(srv.URL), openMigratedDB(t, "pickup2.db").DB, hooks); err != nil {
		t.Fatal(err)
	}
	if got := cloud.snapshot(); len(got) != 1 || got[0]["directive_id"] != "d-t" {
		t.Fatalf("results = %v", got)
	}
}

func TestApplyGuestOrder_PickupRefusals(t *testing.T) {
	d := toDirective(t, pickupDirective("d1", "g1", guestLine("itm-1", 1)))
	for _, code := range []string{GuestOrderPaused, GuestOrderPriceChanged, GuestOrderBusy, GuestOrderSoldOut, GuestOrderClosing, GuestOrderOther} {
		h := Hooks{GuestOrder: func(context.Context, GuestOrder) (GuestOrderOutcome, error) {
			return GuestOrderOutcome{Refusal: code}, nil
		}}
		if r := applyGuestOrder(context.Background(), d, h); r.status != "failed" || r.msg != code {
			t.Errorf("%s: %+v", code, r)
		}
	}
}

func TestBuildSyncRequest_OnlineOrdersMainTillOnly(t *testing.T) {
	ctx, settings := context.Background(), data.NewSettingsRepo(testDB(t))
	hooks := Hooks{DeviceExtra: func(context.Context) map[string]any {
		return map[string]any{OnlineOrdersField: map[string]any{"enabled": true}}
	}}
	if _, ok := buildSyncRequest(ctx, testCfg(""), settings, hooks).devices[0][OnlineOrdersField]; !ok {
		t.Fatal("main till dropped online_orders")
	}
	if err := settings.Set(ctx, "sync.primary_url", "http://main:8080"); err != nil {
		t.Fatal(err)
	}
	if _, ok := buildSyncRequest(ctx, testCfg(""), settings, hooks).devices[0][OnlineOrdersField]; ok {
		t.Fatal("a replica reported online_orders")
	}
}

// A website order is made before it is paid, so its customer sees the
// kitchen's state instead of "waiting for payment".
func TestOrderTrackingPushShowsTheKitchenStageOfAWebsiteOrder(t *testing.T) {
	d := openMigratedDB(t, "tracking-online.db").DB
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
	const tok = "33333333333333333333333333333333"
	holdTracked(t, d, "hold-1", tok, "C-3", now.Add(-time.Minute))
	repo := data.NewOnlineOrdersRepo(d)
	if err := repo.Add(ctx, data.OnlineOrder{ID: "g1", DirectiveID: "d1", LinesJSON: "[]", PreviewJSON: "[]", Currency: "EUR", ExpiresAt: now.Add(time.Minute).Format(time.RFC3339)}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Accept(ctx, "g1", "", data.OnlineOrderAcceptance{CounterOrderID: "hold-1", DisplayNo: "C-3", TrackingToken: tok, Currency: "EUR"}, now); err != nil {
		t.Fatal(err)
	}
	if got := pushedTracking(t, d)[tok]; got["status"] != "preparing" {
		t.Fatalf("accepted order = %v", got)
	}
	if _, err := repo.MarkReady(ctx, "g1", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := pushedTracking(t, d)[tok]; got["status"] != "ready" || got["status_updated_at"] != now.Add(time.Second).Format(time.RFC3339) {
		t.Fatalf("ready order = %v", got)
	}
}

func TestSnapshotItemUnavailableUntil(t *testing.T) {
	db := testsupport.NewCatalogTestDB(t)
	testsupport.SeedItem(t, db, testsupport.ItemSeed{ID: "on", SKU: "on", Name: "On", BasePrice: 100, IsActive: true})
	testsupport.SeedItem(t, db, testsupport.ItemSeed{ID: "off", SKU: "off", Name: "Off", BasePrice: 100, IsActive: true})
	if _, err := db.Exec(`UPDATE items SET unavailable_until = ? WHERE id = 'off'`, data.UnavailableIndefinitely); err != nil {
		t.Fatal(err)
	}
	items, err := data.NewCatalogRepo(db).CatalogSnapshotItems(context.Background())
	if err != nil || len(items) != 2 || items[0].UnavailableUntil != data.UnavailableIndefinitely || items[1].UnavailableUntil != "" {
		t.Fatalf("items = %+v %v", items, err)
	}
	if b, _ := json.Marshal(snapshotItemRow{}); strings.Contains(string(b), "unavailable_until") {
		t.Fatalf("an item on sale carries the field: %s", b)
	}
}

// Review H2: the till counts down from the seconds the cloud says are left,
// on its own clock; the cloud's expires_at is not compared with a till clock
// that may be minutes wrong.
func TestDecodeGuestOrder_PickupCountsDownFromTimeLeft(t *testing.T) {
	d := pickupDirective("d1", "g1", guestLine("itm-1", 2))
	p := d["payload"].(map[string]any)
	p["expires_at"] = time.Now().Add(-9 * time.Minute).UTC().Format(time.RFC3339) // as a till 9 minutes fast or slow would read it
	p["expires_in_s"] = 420
	o, refusal := decodeGuestOrder(toDirective(t, d))
	if left := time.Until(o.ExpiresAt); refusal != "" || left < 418*time.Second || left > 420*time.Second {
		t.Fatalf("expires in %v (%q)", left, refusal)
	}
}

// Review H2: an accept the cloud refuses because the customer was already
// told "not accepted" is marked on the order, so staff see it; it is not retried.
func TestTick_PickupAcceptTooLateIsShown(t *testing.T) {
	d := pickupDirective("d1", "g1", guestLine("itm-1", 1))
	// The cloud no longer hands over an expired order: the second tick only
	// shows whether the refused result is retried.
	cloud := &guestCloud{batches: [][]map[string]any{{d}, {}}, resultStatus: func(string) int { return 409 }}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	db := openMigratedDB(t, "pickuplate.db").DB
	ctx := context.Background()
	hooks := Hooks{GuestOrder: func(context.Context, GuestOrder) (GuestOrderOutcome, error) {
		return GuestOrderOutcome{Waiting: true}, nil
	}}
	now := time.Now()
	repo := data.NewOnlineOrdersRepo(db)
	if err := repo.Add(ctx, data.OnlineOrder{ID: "g1", DirectiveID: "d1", LinesJSON: "[]", PreviewJSON: "[]", Currency: "EUR", ExpiresAt: now.Add(time.Minute).UTC().Format(time.RFC3339)}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Accept(ctx, "g1", "", data.OnlineOrderAcceptance{CounterOrderID: "hold-1", DisplayNo: "C-1", TrackingToken: "tok", Currency: "EUR", TotalMinor: 900}, now); err != nil {
		t.Fatal(err)
	}
	if err := Tick(ctx, testCfg(srv.URL), db, hooks); err != nil {
		t.Fatal(err)
	}
	o, _, err := repo.Get(ctx, "g1")
	if err != nil || o.Refusal != data.OnlineOrderToldExpired || o.State != data.OnlineOrderAccepted {
		t.Fatalf("order = %+v %v", o, err)
	}
	if err := Tick(ctx, testCfg(srv.URL), db, hooks); err != nil {
		t.Fatal(err)
	}
	if n := len(cloud.snapshot()); n != 1 {
		t.Errorf("%d result posts, want 1 (not retried)", n)
	}
}

// Review N1: the cloud says with the check-in that the shop's limit of
// website orders is reached; the till keeps when, so its staff see it.
func TestTick_OnlineOrdersLimitIsKept(t *testing.T) {
	db := openMigratedDB(t, "limited.db").DB
	ctx := context.Background()
	settings := data.NewSettingsRepo(db)
	for _, limited := range []bool{true, false} {
		cloud := &guestCloud{extra: map[string]any{"online_orders_limited": limited}}
		srv := httptest.NewServer(cloud.handler())
		if err := Tick(ctx, testCfg(srv.URL), db, Hooks{}); err != nil {
			t.Fatal(err)
		}
		srv.Close()
		v, _, _ := settings.Get(ctx, OnlineOrdersLimitedKey)
		if _, err := time.Parse(time.RFC3339, v); (err == nil) != limited {
			t.Errorf("limited %v: kept %q", limited, v)
		}
	}
}

// Review N2: while this till takes website orders it checks in at least
// every websiteOrdersTick (jitter included it stays under the cloud's 150 s
// presence window); otherwise the normal tick.
func TestScheduler_FasterWhileWebsiteOrdersAreOn(t *testing.T) {
	db := openMigratedDB(t, "fasttick.db").DB
	ctx := context.Background()
	settings := data.NewSettingsRepo(db)
	s := &scheduler{rng: func() float64 { return 1 }} // the longest jitter
	noteWebsiteOrders(ctx, settings)
	if got := s.next(nil); got < tickInterval() {
		t.Errorf("off: wait %v", got)
	}
	_ = settings.Set(ctx, entitlement.KeyOnlineOrders, "true")
	_ = settings.Set(ctx, "delivery.online_orders", "on")
	noteWebsiteOrders(ctx, settings)
	if got := s.next(nil); got >= 150*time.Second || got > websiteOrdersTick*6/5 {
		t.Errorf("on: wait %v", got)
	}
	_ = settings.Set(ctx, "delivery.online_orders", "off")
	noteWebsiteOrders(ctx, settings)
	if got := s.next(nil); got < tickInterval() {
		t.Errorf("turned off: wait %v", got)
	}
}

// Round 2 survivor: expires_in_s has an upper bound; a value past it is a bad
// order, not a countdown of hours.
func TestDecodeGuestOrder_TimeLeftUpperBound(t *testing.T) {
	for left, ok := range map[float64]bool{maxPickupSecondsLeft: true, maxPickupSecondsLeft + 1: false, 86400: false} {
		d := pickupDirective("d1", "g1", guestLine("itm-1", 1))
		d["payload"].(map[string]any)["expires_in_s"] = left
		if _, refusal := decodeGuestOrder(toDirective(t, d)); (refusal == "") != ok {
			t.Errorf("expires_in_s %v: refusal %q", left, refusal)
		}
	}
}

// Mutant T29: the catalogue snapshot carries an item's sold-out time.
func TestSnapshotPushCarriesUnavailableUntil(t *testing.T) {
	cloud := &fakeCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	db := testsupport.NewCatalogTestDB(t)
	if _, err := db.Exec(`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT, updated_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	testsupport.SeedItem(t, db, testsupport.ItemSeed{ID: "off", SKU: "off", Name: "Off", BasePrice: 100, IsActive: true})
	if _, err := db.Exec(`UPDATE items SET unavailable_until = ? WHERE id = 'off'`, data.UnavailableIndefinitely); err != nil {
		t.Fatal(err)
	}
	if err := pushSnapshotIfChanged(context.Background(), testCfg(srv.URL), db, nil); err != nil {
		t.Fatal(err)
	}
	row := cloud.snapshots[0]["items"].([]any)[0].(map[string]any)
	if row["unavailable_until"] != data.UnavailableIndefinitely {
		t.Errorf("snapshot row = %v", row)
	}
}

// Round 3 F6 and mutants: the 45 s pace is exact, needs the plan (the
// entitlement) as well as the shop's switch, and a failed check-in backs off
// from it rather than from the 2-minute tick.
func TestScheduler_WebsiteOrdersPaceAndBackoff(t *testing.T) {
	db := openMigratedDB(t, "fasttick2.db").DB
	ctx := context.Background()
	settings := data.NewSettingsRepo(db)
	t.Cleanup(func() { websiteOrdersOn.Store(false) })
	if websiteOrdersTick != 45*time.Second {
		t.Errorf("websiteOrdersTick = %v, want 45s", websiteOrdersTick)
	}
	_ = settings.Set(ctx, "delivery.online_orders", "on")
	noteWebsiteOrders(ctx, settings)
	short := &scheduler{rng: func() float64 { return 0 }}
	if got := short.next(nil); got < tickInterval()*4/5 {
		t.Errorf("switch on, no plan: wait %v, want the normal tick", got)
	}
	_ = settings.Set(ctx, entitlement.KeyOnlineOrders, "true")
	noteWebsiteOrders(ctx, settings)
	if got := short.next(nil); got != 36*time.Second {
		t.Errorf("on: shortest wait %v, want 36s (0.8 x 45 s)", got)
	}
	long := &scheduler{rng: func() float64 { return 1 }}
	if got := long.next(errors.New("cloud down")); got > 2*websiteOrdersTick {
		t.Errorf("first failure while on: wait %v, want at most %v", got, 2*websiteOrdersTick)
	}
}
