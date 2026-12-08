package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// ut-docs#7460: a replica's recover attempt runs on its own goroutine; a sale
// started while the main till is slow to answer finishes first.
func TestReplicaRecover_SaleCompletesDuringAttempt(t *testing.T) {
	gate, reached := make(chan struct{}), make(chan struct{}, 1)
	main := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case reached <- struct{}{}:
		default:
		}
		<-gate
		w.WriteHeader(http.StatusNotFound) // "not this way": nothing changes
	}))
	defer main.Close()

	d, err := db.Open(testsupport.MigratedDBFile(t, "sale.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	for _, s := range []string{
		`INSERT INTO stock_locations (id, name) VALUES ('loc1', 'Main')`,
		`INSERT INTO items (id, sku, name, base_price, is_active) VALUES ('itm1', 'SKU1', 'Coffee Beans', 1000, 1)`,
		`INSERT INTO inventory (id, item_id, variant_id, location_id, quantity, updated_at) VALUES ('inv1', 'itm1', NULL, 'loc1', 5000, datetime('now'))`,
		`INSERT OR IGNORE INTO payment_methods (id, name, type, is_active) VALUES ('cash', 'Cash', 'cash', 1)`,
	} {
		if _, err := d.DB.Exec(s); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	kv := data.NewSettingsRepo(d.DB)
	for k, v := range map[string]string{
		"sync.primary_url": main.URL, "sync.bearer": "replica-bearer", "sync.till_id": "till-row-2",
		"marketplace.device_id": "till-replica", "marketplace.device_till_id": "till-row-2",
		"marketplace.store_id": "store-x", "marketplace.merchant_id": "store-x",
		"marketplace.token": "dead-token-0000000001", "marketplace.public_key": "cd" + "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd",
		"marketplace.device_registered": "till-replica",
	} {
		if err := kv.Set(t.Context(), k, v); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	enroll.Init(ctx, cfg, kv, &wg)
	// enroll.Init sets package-global state; reset it so later tests (the salon
	// golden's "Marketplace: not connected" chip) see a clean, unregistered till.
	t.Cleanup(func() { enroll.Init(context.Background(), &config.Config{}, newMemKV(), &sync.WaitGroup{}) })
	kick := enroll.StartReplicaRecover(ctx, enroll.ReplicaRecoverDeps{
		Cfg: cfg, KV: kv, Eligible: func() bool { return true },
		Pause: func(context.Context, time.Duration) {},
	}, &wg)
	t.Cleanup(func() { cancel(); wg.Wait() })

	kick()
	select {
	case <-reached:
	case <-time.After(10 * time.Second):
		t.Fatal("the replica never asked its main till")
	}
	done := make(chan error, 1)
	go func() {
		for i := 0; i < 10; i++ {
			if _, err := pos.CompleteSale(context.Background(), d.DB, pos.SaleInput{
				SaleType: "sale", Currency: "GBP", TaxInclusive: true, CashierID: "system", ActorID: "system", AllowNegativeInventory: true,
				Lines:    []pos.SaleLineInput{{ItemID: "itm1", Name: "Coffee Beans", Qty: 1, UnitPrice: money.FromMinor(1000), TaxRateBasisPoints: 1900, LocationID: "loc1"}},
				Payments: []pos.PaymentInput{{MethodID: "cash", Amount: money.FromMinor(1000)}},
			}); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("a sale failed during the attempt: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("sales were blocked while the main till was slow to answer")
	}
	close(gate)
}
