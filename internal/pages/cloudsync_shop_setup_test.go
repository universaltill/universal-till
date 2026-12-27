package pages

import (
	"context"
	"reflect"
	"sort"
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Every shop setup type has a handler wired, so a feature only fills in its
// own file.
func TestShopSetupHooksAreWired(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	hooks := buildCloudHooks(d, func(context.Context) {})
	want := []string{
		cloudsync.TypeActivateRegister, cloudsync.TypeRetireRegister, cloudsync.TypeSaveRegister, cloudsync.TypeSaveTable, cloudsync.TypeSaveTaxCode,
		cloudsync.TypeSetFloorPlan, cloudsync.TypeSetItemsTaxCode, cloudsync.TypeSetOptionTaxCodes,
		cloudsync.TypeSetReceiptLogo, cloudsync.TypeSetTableEnabled, cloudsync.TypeTestPrint,
		// ut-docs#8963
		"generate_missing_skus", "set_payment_settings", "set_sell_screen", "start_update",
		cloudsync.TypeSetPrinter, cloudsync.TypeFindPrinters, cloudsync.TypeSetStationPrinter, cloudsync.TypeSetItemStations,
		cloudsync.TypeFindCardReaders, cloudsync.TypeAddCardReader, cloudsync.TypeChangeCardReader, cloudsync.TypeRemoveCardReader,
		cloudsync.TypeSetShopCurrency, cloudsync.TypeSetReportStorage,
	}
	got := make([]string, 0, len(hooks.ShopSetup))
	for k, h := range hooks.ShopSetup {
		if h == nil {
			t.Errorf("%s has a nil handler", k)
		}
		got = append(got, k)
	}
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("handlers = %v, want %v", got, want)
	}
}

// A handler that is not built yet refuses with the wording the cloud reads as
// "this till is too old"; it never answers as applied.
func TestShopSetupEmptyHandlersRefuse(t *testing.T) {
	typ := cloudsync.TypeSetReceiptLogo
	msg, err := shopSetupNotBuilt(typ)(context.Background(), nil)
	if msg != "" || err == nil || err.Error() != typ+" is not supported on this till" {
		t.Fatalf("msg=%q err=%v", msg, err)
	}
}

// A report that answers nil is left out (the cloud keeps its copy) and does
// not hold back the other lists; one that answers a list rides along.
func TestShopSetupReportsJoinTheConfigReport(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	old := shopSetupReports
	t.Cleanup(func() { shopSetupReports = old })
	shopSetupReports = map[string]shopSetupReport{
		"floor_plan": func(context.Context, *common.Deps) any { return nil },
		"tax_codes":  func(context.Context, *common.Deps) any { return []map[string]any{{"id": "t1"}} },
	}
	extra := map[string]any{}
	(&configReportGate{}).add(context.Background(), d, extra)
	if _, ok := extra["categories"]; !ok {
		t.Fatal("categories were held back")
	}
	if _, ok := extra["floor_plan"]; ok {
		t.Fatal("a nil report was sent: the cloud would read it as an empty list")
	}
	if got, ok := extra["tax_codes"].([]map[string]any); !ok || len(got) != 1 {
		t.Fatalf("tax_codes = %v", extra["tax_codes"])
	}
}

func TestShopSetupReportKeysAreTheGatedOnes(t *testing.T) {
	gated := map[string]bool{}
	for _, k := range cloudsync.GatedReportKeys {
		gated[k] = true
	}
	for _, k := range []string{"tax_codes", "floor_plan", "receipt_logo", "printer_setup", "item_stations", "card_reader_setup", "shop_basics", "payment_settings", "vouchers", "low_stock", "shop_alerts"} {
		if shopSetupReports[k] == nil || !gated[k] {
			t.Errorf("%s: report %v, gated %v", k, shopSetupReports[k] != nil, gated[k])
		}
	}
}
