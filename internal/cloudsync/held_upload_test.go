package cloudsync

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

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

// Once the switch is on, the probe passes and the same round delivers rows; a
// later 404 (switch turned off again) makes the next round probe again.
func TestHeldUploads_ProbeThenRowsAndReProbeAfterTheSwitchGoesOff(t *testing.T) {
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
	pushPromotionsCloud(ctx, cfg, d.DB) // the row is refused 404: class paused, probe needed again
	promotionsCloudClass.reset()
	pushPromotionsCloud(ctx, cfg, d.DB)
	// Round 2 sent the changed row (404, refused) and round 3 only a probe.
	if p, n := cloud.probeCount(), cloud.count(); p != 2 || n != 2 {
		t.Fatalf("after a 404 the next round must probe first: %d probes, %d posts, want 2 and 2", p, n)
	}
}

// The probe answer belongs to one shop: after the till moves to another store
// id, the first round probes again before any row goes to the new shop.
func TestHeldUploads_ANewStoreIDProbesAgain(t *testing.T) {
	freshPromotions(t)
	cloud := &journalCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	ctx := context.Background()
	if _, err := postHeldBatch(ctx, testCfg(srv.URL), promotionsCloudClass, "store-1", []byte(`{"store_id":"store-1","rows":[{"code":"A"}]}`)); err != nil {
		t.Fatalf("first shop: %v", err)
	}
	cloud.setStatus(http.StatusNotFound)
	_, _ = postHeldBatch(ctx, testCfg(srv.URL), promotionsCloudClass, "store-2", []byte(`{"store_id":"store-2","rows":[{"code":"B"}]}`))
	if n := cloud.count(); n != 1 {
		t.Fatalf("%d row batches sent, want 1: the new shop's rows went before its probe", n)
	}
}
