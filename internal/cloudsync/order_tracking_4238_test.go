package cloudsync

import (
	"context"
	"database/sql"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

func pushedTracking(t *testing.T, d *sql.DB) map[string]map[string]any {
	t.Helper()
	cloud := &fakeCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	if err := pushOrderTrackingIfChanged(context.Background(), testCfg(srv.URL), d); err != nil {
		t.Fatal(err)
	}
	if len(cloud.tracking) != 1 {
		t.Fatalf("tracking pushes = %d, want 1", len(cloud.tracking))
	}
	out := map[string]map[string]any{}
	for _, o := range cloud.tracking[0]["orders"].([]any) {
		m := o.(map[string]any)
		out[m["token"].(string)] = m
	}
	return out
}

func holdTracked(t *testing.T, d *sql.DB, id, token, displayNo string, updated time.Time) {
	t.Helper()
	payload := fmt.Sprintf(`{"display_no":%q,"tracking_token":%q}`, displayNo, token)
	at := updated.UTC().Format("2006-01-02 15:04:05")
	if _, err := d.Exec(`INSERT INTO held_sales (id, label, total_minor, line_count, payload, created_at, updated_at) VALUES (?,?,?,?,?,?,?)`,
		id, "secret label", 100, 1, payload, at, at); err != nil {
		t.Fatal(err)
	}
}

// ut-docs#4238: an unpaid pay-at-counter order reaches the cloud page too, by
// the customer's own number and nothing else.
func TestOrderTrackingPushCarriesHeldOrders(t *testing.T) {
	d := openMigratedDB(t, "cloudsync-tracking-held.db").DB
	now := time.Now().UTC().Truncate(time.Second)
	const waiting, stale = "11111111111111111111111111111111", "22222222222222222222222222222222"
	paid := seedTrackedSale(t, d, "sale-1", "R-1", "preparing", now.Format(time.RFC3339))
	if _, err := d.Exec(`UPDATE sales SET display_no='C-7' WHERE id='sale-1'`); err != nil {
		t.Fatal(err)
	}
	holdTracked(t, d, "held-1", waiting, "C-8", now.Add(-time.Minute))
	holdTracked(t, d, "held-2", stale, "C-2", now.Add(-3*time.Hour))
	holdTracked(t, d, "held-3", paid, "C-7", now) // a leftover mirror of the paid order
	if _, err := d.Exec(`INSERT INTO held_sales (id, label, total_minor, line_count, payload) VALUES ('held-4','x',1,1,'not json'),('held-5','x',1,1,'{}')`); err != nil {
		t.Fatal(err)
	}

	got := pushedTracking(t, d)
	if len(got) != 2 {
		t.Fatalf("pushed %v, want the paid order and the one waiting", got)
	}
	want := map[string]any{"token": waiting, "receipt_no": "C-8", "display_no": "C-8", "status": "awaiting_payment",
		"status_updated_at": now.Add(-time.Minute).Format(time.RFC3339)}
	if fmt.Sprint(got[waiting]) != fmt.Sprint(want) {
		t.Errorf("held order = %v, want exactly %v", got[waiting], want)
	}
	if s := got[paid]; s["status"] != "preparing" || s["display_no"] != "C-7" {
		t.Errorf("paid order = %v, want its sale's status and number", s)
	}
}

// A voided sale is no order to follow.
func TestOrderTrackingPushDropsVoidedSales(t *testing.T) {
	d := openMigratedDB(t, "cloudsync-tracking-void.db").DB
	seedTrackedSale(t, d, "sale-1", "R-1", "preparing", time.Now().UTC().Format(time.RFC3339))
	if _, err := d.Exec(`UPDATE sales SET status='voided'`); err != nil {
		t.Fatal(err)
	}
	if got := pushedTracking(t, d); len(got) != 0 {
		t.Fatalf("pushed %v, want nothing", got)
	}
}

// The cloud refuses a list over its limit whole (400), which would stop
// tracking for the shop. The newest orders win; a waiting one is never cut.
func TestOrderTrackingPushStaysUnderTheCloudsLimit(t *testing.T) {
	old := orderTrackingMaxOrders
	orderTrackingMaxOrders = 3
	t.Cleanup(func() { orderTrackingMaxOrders = old })
	d := openMigratedDB(t, "cloudsync-tracking-cap.db").DB
	now := time.Now().UTC()
	toks := make([]string, 4)
	for i := range toks {
		no := fmt.Sprintf("R-%d", i)
		toks[i] = seedTrackedSale(t, d, "s"+no, no, "preparing", now.Format(time.RFC3339))
		if _, err := d.Exec(`UPDATE sales SET created_at=? WHERE receipt_no=?`, now.Add(time.Duration(i-10)*time.Minute).Format(time.RFC3339), no); err != nil {
			t.Fatal(err)
		}
	}
	const waiting = "11111111111111111111111111111111"
	holdTracked(t, d, "held-1", waiting, "C-8", now)
	got := pushedTracking(t, d)
	if len(got) != 3 || got[waiting] == nil || got[toks[3]] == nil || got[toks[2]] == nil {
		t.Fatalf("pushed %v, want the waiting order and the two newest sales", got)
	}
}

// Review N6(a): an accepted website order whose parked order the shop
// cancelled reaches the cloud as "cancelled", for as long as a finished order
// does.
func TestOrderTrackingPushCarriesCancelledWebsiteOrders(t *testing.T) {
	d := openMigratedDB(t, "cloudsync-tracking-cancelled.db").DB
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
	const tok, old = "33333333333333333333333333333333", "44444444444444444444444444444444"
	repo := data.NewOnlineOrdersRepo(d)
	for id, token := range map[string]string{"g1": tok, "g2": old} {
		if err := repo.Add(ctx, data.OnlineOrder{ID: id, DirectiveID: "dir-" + id, LinesJSON: "[]", QuotedMinor: 300, Currency: "EUR",
			ReceivedAt: now.Format(time.RFC3339), ExpiresAt: now.Add(9 * time.Minute).Format(time.RFC3339)}, now); err != nil {
			t.Fatal(err)
		}
		if done, err := repo.Accept(ctx, id, "", data.OnlineOrderAcceptance{CounterOrderID: "hold-" + id, DisplayNo: "C-" + id, TrackingToken: token, TotalMinor: 300, Currency: "EUR"}, now); !done || err != nil {
			t.Fatal(done, err)
		}
	}
	if _, err := repo.MarkCancelled(ctx, "hold-g1", now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.MarkCancelled(ctx, "hold-g2", now.Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Round 3 mutant: a cancelled website order whose token is also a sale
	// (paid) or parked again is never listed beside it.
	const paidTok, parkedTok = "55555555555555555555555555555555", "66666666666666666666666666666666"
	for id, token := range map[string]string{"g3": paidTok, "g4": parkedTok} {
		if err := repo.Add(ctx, data.OnlineOrder{ID: id, DirectiveID: "dir-" + id, LinesJSON: "[]", QuotedMinor: 300, Currency: "EUR",
			ReceivedAt: now.Format(time.RFC3339), ExpiresAt: now.Add(9 * time.Minute).Format(time.RFC3339)}, now); err != nil {
			t.Fatal(err)
		}
		if done, err := repo.Accept(ctx, id, "", data.OnlineOrderAcceptance{CounterOrderID: "hold-" + id, DisplayNo: "C-" + id, TrackingToken: token, TotalMinor: 300, Currency: "EUR"}, now); !done || err != nil {
			t.Fatal(done, err)
		}
		if _, err := repo.MarkCancelled(ctx, "hold-"+id, now.Add(-time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	paidSale := seedTrackedSale(t, d, "sale-p", "R-9", "preparing", now.Format(time.RFC3339))
	if _, err := d.Exec(`UPDATE sales SET tracking_token = ? WHERE id = 'sale-p'`, paidTok); err != nil {
		t.Fatal(err)
	}
	_ = paidSale
	holdTracked(t, d, "held-9", parkedTok, "C-g4", now)
	got := pushedTracking(t, d)
	if s := got[tok]; s == nil || s["status"] != "cancelled" || s["display_no"] != "C-g1" || s["status_updated_at"] != now.Add(-time.Minute).Format(time.RFC3339) || s["unpaid"] != true {
		t.Errorf("cancelled website order = %v (all %v)", s, got)
	}
	if s := got[paidTok]; s == nil || s["status"] != "preparing" || s["unpaid"] != nil {
		t.Errorf("the paid order's token = %v, want only its sale", s)
	}
	if s := got[parkedTok]; s == nil || s["status"] != "awaiting_payment" || s["unpaid"] != nil {
		t.Errorf("the parked order's token = %v, want only the parked order", s)
	}
	if got[old] != nil {
		t.Errorf("a cancellation older than the tracking expiry is still pushed: %v", got[old])
	}
}
