package cloudsync

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ADR-0275: promotions held in the cloud.

func freshPromotions(t *testing.T) {
	t.Helper()
	promotionsCloudClass.reset()
	promotionsCloudClass.interval.Store(0)
	t.Cleanup(func() { promotionsCloudClass.reset(); promotionsCloudClass.interval.Store(int64(2 * time.Minute)) })
}

func TestPushPromotionsCloud_SendsOnlyWhatChangedAndSkipsSampleData(t *testing.T) {
	freshPromotions(t)
	cloud := &journalCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	d := openMigratedDB(t, "promo-push.db")
	aggExec(t, d.DB, `INSERT INTO promotions (code, type, value, description, starts_at, ends_at, is_active) VALUES ('SUMMER10', 'percent', 1000, 'Summer', '2026-06-01', '2026-08-31 23:59:59', 1)`)
	aggExec(t, d.DB, `INSERT INTO promotions (code, type, value, is_active) VALUES ('FIVEOFF', 'amount', 500, 0)`)
	aggExec(t, d.DB, `INSERT INTO promotions (code, type, value, is_sample_data) VALUES ('SAMPLE', 'amount', 100, 1)`)
	cfg := testCfg(srv.URL)
	ctx := context.Background()

	pushPromotionsCloud(ctx, cfg, d.DB)
	posts := cloud.all()
	if len(posts) != 1 || len(posts[0].rows) != 2 || posts[0].path != "/v1/stores/promotions" || posts[0].storeID != "store-1" {
		t.Fatalf("posts = %+v", posts)
	}
	byCode := map[string]map[string]any{}
	for _, r := range posts[0].rows {
		byCode[r["code"].(string)] = r
	}
	s := byCode["SUMMER10"]
	if s == nil || byCode["SAMPLE"] != nil || s["rev"] != float64(1) || s["type"] != "percent" || s["value"] != float64(1000) ||
		s["is_active"] != true || s["deleted"] != false || s["ends_at"] != "2026-08-31 23:59:59" {
		t.Fatalf("SUMMER10 = %v (sample present: %v)", s, byCode["SAMPLE"] != nil)
	}
	if byCode["FIVEOFF"]["is_active"] != false {
		t.Fatalf("FIVEOFF = %v", byCode["FIVEOFF"])
	}

	promotionsCloudClass.lastNS.Store(0)
	pushPromotionsCloud(ctx, cfg, d.DB)
	if cloud.count() != 1 {
		t.Fatalf("an unchanged round posted again")
	}
	aggExec(t, d.DB, `UPDATE promotions SET value = 1500 WHERE code = 'SUMMER10'`)
	promotionsCloudClass.lastNS.Store(0)
	pushPromotionsCloud(ctx, cfg, d.DB)
	posts = cloud.all()
	if len(posts) != 2 || len(posts[1].rows) != 1 || posts[1].rows[0]["rev"] != float64(2) || posts[1].rows[0]["value"] != float64(1500) {
		t.Fatalf("after edit = %+v", posts)
	}
}

func TestPushPromotionsCloud_FailureRecordsNothingAndNotEnabledPauses(t *testing.T) {
	freshPromotions(t)
	cloud := &journalCloud{}
	cloud.setStatus(http.StatusServiceUnavailable)
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	d := openMigratedDB(t, "promo-fail.db")
	aggExec(t, d.DB, `INSERT INTO promotions (code, type, value) VALUES ('A', 'amount', 100)`)
	repo := data.NewPOSRepo(d.DB)
	pushPromotionsCloud(context.Background(), testCfg(srv.URL), d.DB)
	if l, _ := repo.PromotionsCloudLedger(context.Background()); len(l) != 0 {
		t.Fatalf("ledger after a failed round = %v", l)
	}
	cloud.setStatus(http.StatusNotFound)
	promotionsCloudClass.lastNS.Store(0)
	pushPromotionsCloud(context.Background(), testCfg(srv.URL), d.DB)
	promotionsCloudClass.lastNS.Store(0)
	pushPromotionsCloud(context.Background(), testCfg(srv.URL), d.DB)
	if n, p := cloud.count(), cloud.probeCount(); n != 0 || p != 2 {
		t.Fatalf("posts/probes = %d/%d, want 0/2 (failed probe, 404 probe, paused; no promotion sent)", n, p)
	}
}

func TestDecodeSavePromotion(t *testing.T) {
	ok := directive{ID: "d1", Type: "save_promotion", Payload: map[string]any{"code": "X1", "type": "percent", "value": 1000.0, "ends_at": "2031-12-31"}}
	p, bad := decodeSavePromotion(ok)
	if bad != "" || p.Code != "X1" || p.Value != 1000 || p.Type != "percent" || !p.IsActive || p.Customer != nil || p.EndsAt != "2031-12-31" {
		t.Fatalf("decoded = %+v %q", p, bad)
	}
	clear := directive{Payload: map[string]any{"code": "X1", "type": "amount", "value": 5.0, "customer_id": "", "is_active": false}}
	if p, bad := decodeSavePromotion(clear); bad != "" || p.Customer == nil || *p.Customer != "" || p.IsActive {
		t.Fatalf("clear customer = %+v %q", p, bad)
	}
	for name, pl := range map[string]map[string]any{
		"no code":      {"type": "amount", "value": 5.0},
		"bad type":     {"code": "X", "type": "bogus", "value": 5.0},
		"zero value":   {"code": "X", "type": "amount", "value": 0.0},
		"over 100 pct": {"code": "X", "type": "percent", "value": 10001.0},
		"bad active":   {"code": "X", "type": "amount", "value": 5.0, "is_active": 7.0},
	} {
		if _, bad := decodeSavePromotion(directive{Payload: pl}); bad == "" {
			t.Errorf("%s: expected a refusal", name)
		}
	}
	if _, bad := decodeDeletePromotion(directive{Payload: map[string]any{}}); bad == "" {
		t.Error("delete without code accepted")
	}
}

func TestPromotionChangesAreMainTillOnly(t *testing.T) {
	for _, ty := range []string{"save_promotion", "delete_promotion"} {
		if !mainTillOnlyTypes[ty] {
			t.Errorf("%s must stay pending for the main till on a satellite", ty)
		}
	}
}
