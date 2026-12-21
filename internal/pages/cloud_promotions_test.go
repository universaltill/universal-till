package pages

import (
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
)

// ADR-0276: my. promotion change requests applied on the main till.

// promoOf returns the promotion with code from the admin list (the test deps
// seed an unrelated PROMO50).
func promoOf(t *testing.T, repo *data.POSRepo, code string) (data.PromotionAdmin, bool) {
	t.Helper()
	list, err := repo.ListPromotionsForAdmin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		if p.Code == code {
			return p, true
		}
	}
	return data.PromotionAdmin{}, false
}

func TestCloudSavePromotion_CreatesEditsDeactivatesAndKeepsTheRules(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	repo := data.NewPOSRepo(dp.Db)
	ctx := t.Context()
	if _, err := cloudSavePromotion(ctx, dp, cloudsync.PromotionDirective{Code: "SPRING", Type: "percent", Value: 1500,
		StartsAt: "2026-03-01", EndsAt: "2026-03-31", IsActive: true}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if p, ok := promoOf(t, repo, "SPRING"); !ok || p.Value != 1500 || !p.IsActive || p.EndsAt != "2026-03-31 23:59:59" {
		t.Fatalf("created = %+v", p)
	}
	// An edit of the same code updates it and can deactivate it.
	if _, err := cloudSavePromotion(ctx, dp, cloudsync.PromotionDirective{Code: "SPRING", Type: "amount", Value: 250, IsActive: false}); err != nil {
		t.Fatalf("edit: %v", err)
	}
	if p, _ := promoOf(t, repo, "SPRING"); p.Type != "amount" || p.Value != 250 || p.IsActive {
		t.Fatalf("edited = %+v", p)
	}
	// delete deactivates, never removes.
	_, _ = cloudSavePromotion(ctx, dp, cloudsync.PromotionDirective{Code: "SPRING", Type: "amount", Value: 250, IsActive: true})
	if _, err := cloudDeletePromotion(ctx, dp, "SPRING"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if p, ok := promoOf(t, repo, "SPRING"); !ok || p.IsActive {
		t.Fatalf("after delete = %+v (found %v)", p, ok)
	}
	if _, err := cloudDeletePromotion(ctx, dp, "NOPE"); err == nil {
		t.Fatal("deleting an unknown code must fail")
	}
	// The page's own date rules hold, and an unknown customer is refused.
	bad := ""
	for _, p := range []cloudsync.PromotionDirective{
		{Code: "D1", Type: "amount", Value: 5, StartsAt: "2026-05-01", EndsAt: "2026-04-01", IsActive: true},
		{Code: "D2", Type: "amount", Value: 5, StartsAt: "garbage", IsActive: true},
	} {
		if _, err := cloudSavePromotion(ctx, dp, p); err == nil {
			bad += p.Code + " "
		}
	}
	unknown := "nobody"
	if _, err := cloudSavePromotion(ctx, dp, cloudsync.PromotionDirective{Code: "D3", Type: "amount", Value: 5, Customer: &unknown, IsActive: true}); err == nil {
		bad += "D3 "
	}
	if bad != "" {
		t.Fatalf("accepted invalid: %s", bad)
	}
	// The promotion is now pending for the cloud like a till edit.
	pend, _ := repo.PromotionsForCloud(ctx)
	found := false
	for _, p := range pend {
		found = found || p.Code == "SPRING"
	}
	if !found {
		t.Fatalf("promotions for cloud = %+v", pend)
	}
}

func TestCloudSavePromotion_SatelliteRefuses(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	setReplica(t, dp)
	_, err := cloudSavePromotion(t.Context(), dp, cloudsync.PromotionDirective{Code: "X", Type: "amount", Value: 5, IsActive: true})
	if err == nil || !strings.HasPrefix(err.Error(), "this data is primary-wins synced") {
		t.Fatalf("satellite: %v", err)
	}
	if _, err := cloudDeletePromotion(t.Context(), dp, "X"); err == nil {
		t.Fatal("satellite delete must be refused")
	}
}
