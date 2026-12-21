package cloudsync

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ADR-0276 ships dark until the cloud switch is on. While the cloud answers a
// held class with 404 not_enabled (switch off), 402 (plan) or 403 (not the
// main till), no sale, customer or promotion may leave the till: the till asks
// with an empty batch first and sends rows only after the cloud accepted it.
// The customers and promotions below are invented.
func TestHeldUploads_NoRowLeavesTheTillWhileTheCloudSwitchIsOff(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusPaymentRequired, http.StatusForbidden} {
		freshJournal(t)
		freshCustomers(t)
		freshPromotions(t)
		cloud := &journalCloud{}
		cloud.setStatus(status)
		srv := httptest.NewServer(cloud.handler())
		f := seedAggFixture(t, "held-dark-"+itoaJ(status)+".db")
		aggExec(t, f.db, `INSERT OR IGNORE INTO users (id, username, display_name) VALUES ('u-dark', 'dora', 'Dora')`)
		ctx := context.Background()
		if _, err := data.NewPOSRepo(f.db).CreateCustomer(ctx, data.CustomerInput{Name: "Dee Dark", Email: "dee@example.test"}, "u-dark", data.CustomerSourceManual); err != nil {
			t.Fatalf("seed customer: %v", err)
		}
		aggExec(t, f.db, `INSERT INTO promotions (code, type, value) VALUES ('DARK', 'amount', 100)`)
		cfg := testCfg(srv.URL)

		pushSalesJournal(ctx, cfg, f.db)
		pushCustomersCloud(ctx, cfg, f.db)
		pushPromotionsCloud(ctx, cfg, f.db)

		if n := cloud.count(); n != 0 {
			t.Fatalf("status %d: %d batches with rows left the till while the cloud switch is off", status, n)
		}
		if p := cloud.probeCount(); p != 3 {
			t.Fatalf("status %d: %d probes, want one empty probe per class", status, p)
		}
		srv.Close()
	}
}

// Every round that has rows probes first: once the cloud turns a class off, the
// next round sends no row (the probe gets the 404), even on a till that saw
// the class on a minute ago.
func TestHeldUploads_EveryRoundProbesSoNoRowGoesAfterTheSwitchGoesOff(t *testing.T) {
	freshPromotions(t)
	cloud := &journalCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	d := openMigratedDB(t, "held-probe.db")
	aggExec(t, d.DB, `INSERT INTO promotions (code, type, value) VALUES ('P1', 'amount', 100)`)
	ctx := context.Background()
	cfg := testCfg(srv.URL)

	pushPromotionsCloud(ctx, cfg, d.DB)
	if p, posts := cloud.probeCount(), cloud.all(); p != 1 || len(posts) != 1 || len(posts[0].rows) != 1 {
		t.Fatalf("want one empty probe then one row, got %d probes, %d posts", p, len(posts))
	}

	cloud.setStatus(http.StatusNotFound)
	aggExec(t, d.DB, `UPDATE promotions SET value = 200 WHERE code = 'P1'`)
	promotionsCloudClass.lastNS.Store(0)
	pushPromotionsCloud(ctx, cfg, d.DB)
	if p, n := cloud.probeCount(), cloud.count(); p != 2 || n != 1 {
		t.Fatalf("after the switch went off: %d probes, %d row batches, want 2 and 1 (no row sent)", p, n)
	}
}

// Nothing to send: no request at all, not even a probe.
func TestHeldUploads_NothingPendingSendsNothing(t *testing.T) {
	freshPromotions(t)
	freshCustomers(t)
	cloud := &journalCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	d := openMigratedDB(t, "held-empty.db")
	ctx := context.Background()
	cfg := testCfg(srv.URL)
	pushPromotionsCloud(ctx, cfg, d.DB)
	pushCustomersCloud(ctx, cfg, d.DB)
	if p, n := cloud.probeCount(), cloud.count(); p != 0 || n != 0 {
		t.Fatalf("nothing pending sent %d probes, %d batches", p, n)
	}
}

// A cloud that answers 400 to everything (a probe it does not understand, a
// row shape it refuses) must leave every ledger empty: nothing is recorded as
// delivered, and the class pauses.
func TestHeldUploads_A400ToEverythingRecordsNothing(t *testing.T) {
	freshJournal(t)
	freshCustomers(t)
	freshPromotions(t)
	cloud := &journalCloud{}
	cloud.setStatus(http.StatusBadRequest)
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedAggFixture(t, "held-400.db")
	aggExec(t, f.db, `INSERT OR IGNORE INTO users (id, username, display_name) VALUES ('u-r', 'rita', 'Rita')`)
	ctx := context.Background()
	repo := data.NewPOSRepo(f.db)
	if _, err := repo.CreateCustomer(ctx, data.CustomerInput{Name: "Rae Refused"}, "u-r", data.CustomerSourceManual); err != nil {
		t.Fatal(err)
	}
	aggExec(t, f.db, `INSERT INTO promotions (code, type, value) VALUES ('R1', 'amount', 100)`)
	cfg := testCfg(srv.URL)
	pushSalesJournal(ctx, cfg, f.db)
	pushCustomersCloud(ctx, cfg, f.db)
	pushPromotionsCloud(ctx, cfg, f.db)
	if _, held, _ := repo.SalesJournalUploadCounts(ctx); held != 0 {
		t.Fatalf("sales journal holds %d sales after a 400", held)
	}
	if pend, _ := repo.CustomersCloudPending(ctx, 10); len(pend) != 1 {
		t.Fatalf("customer no longer pending after a 400: %v", pend)
	}
	if l, _ := repo.PromotionsCloudLedger(ctx); len(l) != 0 {
		t.Fatalf("promotions ledger after a 400: %v", l)
	}
	if !salesJournalClass.paused(time.Now()) || !customersCloudClass.paused(time.Now()) || !promotionsCloudClass.paused(time.Now()) {
		t.Fatal("a refused probe must pause the class")
	}
}

// The probe passes but the cloud refuses every row: systemic, so the class
// pauses and nothing is recorded as delivered.
func TestHeldUploads_EveryRowRefusedPausesAndRecordsNothing(t *testing.T) {
	freshJournal(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			Rows []map[string]any `json:"rows"`
		}
		_ = json.Unmarshal(raw, &b)
		if len(b.Rows) == 0 {
			_, _ = w.Write([]byte(`{"data":{"accepted":0,"duplicates":0,"rejected":[]},"error":null}`))
			return
		}
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"data":null,"error":{"code":"invalid_request","message":"x"}}`))
	}))
	defer srv.Close()
	f := seedAggFixture(t, "held-allrefused.db")
	ctx := context.Background()
	pushSalesJournal(ctx, testCfg(srv.URL), f.db)
	if _, held, _ := data.NewPOSRepo(f.db).SalesJournalUploadCounts(ctx); held != 0 {
		t.Fatalf("held = %d, want 0 (every row refused)", held)
	}
	if !salesJournalClass.paused(time.Now()) {
		t.Fatal("every row refused must pause the class")
	}
}
