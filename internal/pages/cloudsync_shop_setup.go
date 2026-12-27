package pages

import (
	"context"
	"errors"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Shop setup from my.: the handlers and the reports of tax codes, the receipt
// logo, tables, registers and the test print. Each feature lives in its own
// cloudsync_<feature>.go; this file only names them.

func shopSetupHooks(d *common.Deps) map[string]cloudsync.ShopSetupHook {
	bind := func(f func(context.Context, *common.Deps, cloudsync.ShopSetupPayload) (string, error)) cloudsync.ShopSetupHook {
		return func(ctx context.Context, p cloudsync.ShopSetupPayload) (string, error) { return f(ctx, d, p) }
	}
	return map[string]cloudsync.ShopSetupHook{
		cloudsync.TypeSaveTaxCode:         bind(cloudSaveTaxCode),
		cloudsync.TypeSetItemsTaxCode:     bind(cloudSetItemsTaxCode),
		cloudsync.TypeSetOptionTaxCodes:   bind(cloudSetOptionTaxCodes),
		cloudsync.TypeSetReceiptLogo:      bind(cloudSetReceiptLogo),
		cloudsync.TypeSaveTable:           bind(cloudSaveTable),
		cloudsync.TypeSetTableEnabled:     bind(cloudSetTableEnabled),
		cloudsync.TypeSetFloorPlan:        bind(cloudSetFloorPlan),
		cloudsync.TypeSaveRegister:        bind(cloudSaveRegister),
		cloudsync.TypeRetireRegister:      bind(cloudRetireRegister),
		cloudsync.TypeActivateRegister:    bind(cloudActivateRegister),
		cloudsync.TypeTestPrint:           bind(cloudTestPrint),
		cloudsync.TypeSetPaymentSettings:  bind(cloudSetPaymentSettings),
		cloudsync.TypeSetSellScreen:       bind(cloudSetSellScreen),
		cloudsync.TypeGenerateMissingSKUs: bind(cloudGenerateMissingSKUs),
		cloudsync.TypeStartUpdate:         bind(cloudStartUpdate),
		cloudsync.TypeSetPrinter:          bind(cloudSetPrinter),
		cloudsync.TypeFindPrinters:        bind(cloudFindPrinters),
		cloudsync.TypeSetStationPrinter:   bind(cloudSetStationPrinter),
		cloudsync.TypeSetItemStations:     bind(cloudSetItemStations),
		cloudsync.TypeFindCardReaders:     bind(cloudFindCardReaders),
		cloudsync.TypeAddCardReader:       bind(cloudAddCardReader),
		cloudsync.TypeChangeCardReader:    bind(cloudChangeCardReader),
		cloudsync.TypeRemoveCardReader:    bind(cloudRemoveCardReader),
		cloudsync.TypeSetShopCurrency:     bind(cloudSetShopCurrency),
		cloudsync.TypeSetReportStorage:    bind(cloudSetReportStorage),
	}
}

// shopSetupReport builds one key of the check-in's device report. nil leaves
// the key out: the cloud keeps the copy it has, while an empty list would
// replace it. A read error logs and answers nil.
type shopSetupReport func(ctx context.Context, d *common.Deps) any

// shopSetupReports ride with the config lists (configReportGate); each key is
// in cloudsync.GatedReportKeys. A var so tests can swap it.
var shopSetupReports = map[string]shopSetupReport{
	"tax_codes":         remoteTaxCodesReport,
	"floor_plan":        remoteFloorPlanReport,
	"receipt_logo":      remoteReceiptLogoReport,
	"payment_settings":  remotePaymentSettingsReport,
	"vouchers":          remoteVouchersReport,
	"low_stock":         remoteLowStockReport,
	"shop_alerts":       remoteShopAlertsReport,
	"printer_setup":     remotePrinterSetupReport,
	"item_stations":     remoteItemStationsReport,
	"card_reader_setup": remoteCardReaderSetupReport,
	"shop_basics":       remoteShopBasicsReport,
}

// askedSetupReports are sent only while the cloud asks for them for this shop
// (entitlement.AsksSetupReport): they can hold the shop's network
// addresses or its payment settings.
var askedSetupReports = map[string]bool{"printer_setup": true, "item_stations": true, "card_reader_setup": true, "shop_basics": true,
	"payment_settings": true, "vouchers": true, "low_stock": true, "shop_alerts": true}

// shopSetupNotBuilt is the handler of a type this release does not apply yet.
// The cloud reads the wording as "this till is too old".
func shopSetupNotBuilt(typ string) cloudsync.ShopSetupHook {
	return func(context.Context, cloudsync.ShopSetupPayload) (string, error) {
		return "", errors.New(typ + " is not supported on this till")
	}
}
