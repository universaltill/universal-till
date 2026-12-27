package pages

import (
	"testing"

	"github.com/universaltill/universal-till/internal/entitlement"
)

// The payment settings, vouchers and low stock leave the till only after the
// cloud asked for them, each on its own (ut-docs#8963).
func TestMoneyAndStockReportsAreSentOnlyWhenTheCloudAsks8963(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	names := []string{"payment_settings", "vouchers", "low_stock", "shop_alerts"}
	for _, asked := range append([]string{""}, names...) {
		if err := d.Settings.Set(t.Context(), entitlement.KeySetupReports, asked); err != nil {
			t.Fatal(err)
		}
		extra := map[string]any{}
		(&configReportGate{}).add(t.Context(), d, extra)
		if !hasKey(extra, "categories") {
			t.Fatal("the other lists were held back")
		}
		for _, n := range names {
			if got := hasKey(extra, n); got != (n == asked) {
				t.Errorf("asked for %q: %s sent = %v", asked, n, got)
			}
		}
	}
}
