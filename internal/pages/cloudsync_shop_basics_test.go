package pages

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

func setCurrencyFromMy(d *common.Deps, code string) error {
	_, err := cloudSetShopCurrency(context.Background(), d, cloudsync.ShopSetupPayload{"currency": code})
	return err
}

// A till born in the shop follows the change; one whose shop currency came
// from the cloud must not be flipped back by the next check-in, which still
// carries the old one.
func TestCloudSetShopCurrency_BeforeTheFirstSale(t *testing.T) {
	_, d := newShopCurrencyDeps(t, "GBP", "GBP")
	if err := setCurrencyFromMy(d, "EUR"); err != nil {
		t.Fatal(err)
	}
	reconcileShopCurrency(t.Context(), d)
	if got := d.CurrentState().Currency; got != "EUR" {
		t.Errorf("runtime currency = %q after the next check-in", got)
	}
	if got := settingValue(t, d, common.KeyCurrency); got != "EUR" {
		t.Errorf("stored currency = %q", got)
	}
	if got := settingValue(t, d, common.KeyCurrencyConfirmed); got != "true" {
		t.Errorf("confirmed = %q", got)
	}
	audits := func() (n int, last string) {
		if err := d.Db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(data_json),'') FROM audit_log WHERE action='currency_changed_from_cloud'`).Scan(&n, &last); err != nil {
			t.Fatal(err)
		}
		return n, last
	}
	if n, last := audits(); n != 1 || !strings.Contains(last, `"from":"GBP"`) || !strings.Contains(last, `"to":"EUR"`) {
		t.Errorf("audits = %d %s", n, last)
	}
	if err := setCurrencyFromMy(d, "EUR"); err != nil {
		t.Errorf("the same message again: %v", err)
	}
	if n, _ := audits(); n != 1 {
		t.Errorf("a repeated message was audited: %d", n)
	}
}

func TestCloudSetShopCurrency_Refusals(t *testing.T) {
	_, d := newShopCurrencyDeps(t, "GBP", "")
	wantReason(t, setCurrencyFromMy(d, "ZZZ"), "shopbasics.error.currency_unknown")
	if err := data.NewHeldSalesRepo(d.Db).Upsert(t.Context(), data.HeldSale{ID: "h-1", Label: "Table 1", Payload: "{}"}); err != nil {
		t.Fatal(err)
	}
	wantReason(t, setCurrencyFromMy(d, "EUR"), "shopbasics.error.sale_open")
	if _, err := d.Db.Exec(`DELETE FROM held_sales`); err != nil {
		t.Fatal(err)
	}
	seedShopCurrencySale(t, d)
	wantReason(t, setCurrencyFromMy(d, "EUR"), "shopbasics.error.has_sales")
	if got := d.CurrentState().Currency; got != "GBP" {
		t.Errorf("a refusal changed the currency to %q", got)
	}
	// Another till owns nothing shop-wide.
	if err := d.Settings.Set(t.Context(), "sync.primary_url", "https://main.example.test"); err != nil {
		t.Fatal(err)
	}
	if err := setCurrencyFromMy(d, "EUR"); err == nil {
		t.Error("an additional till took a shop-wide change")
	}
}

func TestCloudSetReportStorage(t *testing.T) {
	_, d := newShopCurrencyDeps(t, "EUR", "")
	set := func(mode string) error {
		_, err := cloudSetReportStorage(t.Context(), d, cloudsync.ShopSetupPayload{"mode": mode})
		return err
	}
	wantReason(t, set("elsewhere"), "settings.retention.err_invalid_mode")
	wantReason(t, set("both"), "settings.retention.err_needs_subscription")
	if got := settingValue(t, d, common.KeyReportRetentionMode); got != "" {
		t.Fatalf("a refusal stored %q", got)
	}
	allowCloudBackup(t, d)
	// "Cloud only" makes the till delete its own reports: not from the cloud,
	// whatever the plan (ADR-0295).
	wantReason(t, set("cloud"), "shopbasics.error.cloud_only_at_till")
	if got := settingValue(t, d, common.KeyReportRetentionMode); got != "" {
		t.Fatalf("a refusal stored %q", got)
	}
	for range 2 { // the second one is a repeated message
		if err := set("both"); err != nil {
			t.Fatal(err)
		}
	}
	if got := settingValue(t, d, common.KeyReportRetentionMode); got != "both" {
		t.Errorf("mode = %q", got)
	}
	var n int
	if err := d.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action='report_retention_mode_changed' AND data_json LIKE '%both%'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("audits = %d %v", n, err)
	}
	if err := set("till"); err != nil {
		t.Errorf("till is always allowed: %v", err)
	}
}

func allowCloudBackup(t *testing.T, d *common.Deps) {
	t.Helper()
	seedRetentionEntitlement(t, d, "pro", "active", time.Now())
	if !reportRetentionCloudAllowed(t.Context(), d, time.Now()) {
		t.Fatal("the seed does not allow cloud backup")
	}
}

func TestShopBasicsReport(t *testing.T) {
	_, d := newShopCurrencyDeps(t, "EUR", "")
	r, ok := remoteShopBasicsReport(t.Context(), d).(shopBasicsReport)
	if !ok || r.Currency != "EUR" || r.CurrencyLocked || r.ReportStorage != "till" || r.CloudStorage || len(r.Currencies) < 100 {
		t.Fatalf("report = %+v", r)
	}
	for _, c := range r.Currencies {
		if want := map[string]int{"EUR": 2, "JPY": 0, "KWD": 3}; want[c.Code] != 0 && c.Decimals != want[c.Code] || c.Code == "JPY" && c.Decimals != 0 {
			t.Errorf("%s has %d decimals", c.Code, c.Decimals)
		}
	}
	seedShopCurrencySale(t, d)
	allowCloudBackup(t, d)
	if r := remoteShopBasicsReport(t.Context(), d).(shopBasicsReport); !r.CurrencyLocked || !r.CloudStorage {
		t.Errorf("with a sale and a plan: %+v", r)
	}
	if err := d.Settings.Set(t.Context(), "sync.primary_url", "https://main.example.test"); err != nil {
		t.Fatal(err)
	}
	if v := remoteShopBasicsReport(t.Context(), d); v != nil {
		t.Errorf("an additional till sent %v", v)
	}
}
