package cloudsync

import (
	"context"
	"errors"
)

// Shop setup directives: the owner sets up tax codes, the receipt logo, the
// tables and the registers in my., and prints a test page. The dispatch here
// only routes a type to its handler (Hooks.ShopSetup); each handler, in
// internal/pages, reads and checks its own payload. A type without a handler
// answers "<type> is not supported on this till", which the cloud shows as
// "this till is too old" (claims.DirectiveReasonCode), never as applied.
const (
	// TypeSaveTaxCode creates or edits a tax code: {id, create?, name?,
	// rate_bp?, takeaway_rate_bp?, clear_takeaway?, keep_charged_takeaway?,
	// takeaway_charged_seen_bp?, active?}.
	TypeSaveTaxCode = "save_tax_code"
	// TypeSetItemsTaxCode gives many items one tax code in one message:
	// {tax_code_id, item_ids (JSON array in a string)}.
	TypeSetItemsTaxCode = "set_items_tax_code"
	// TypeSetOptionTaxCodes sets the tax codes of a modifier group's options:
	// {group_id, options (JSON array of {id, tax_code_id} in a string)}.
	TypeSetOptionTaxCodes = "set_option_tax_codes"
	// TypeSetReceiptLogo sets, places or clears the receipt logo.
	TypeSetReceiptLogo = "set_receipt_logo"
	// TypeSaveTable, TypeSetTableEnabled and TypeSetFloorPlan add or edit a
	// table, turn one on or off (a table is never deleted), and place many.
	TypeSaveTable       = "save_table"
	TypeSetTableEnabled = "set_table_enabled"
	TypeSetFloorPlan    = "set_floor_plan"
	// TypeSaveRegister adds or renames a register; TypeRetireRegister retires
	// one (never deleted); TypeActivateRegister takes a retired one back.
	TypeSaveRegister     = "save_register"
	TypeRetireRegister   = "retire_register"
	TypeActivateRegister = "activate_register"
	// TypeTestPrint prints a test page on one till's own receipt printer:
	// {device_id}. Any till, device-targeted like print_report.
	TypeTestPrint = "test_print"
	// TypeSetPaymentSettings sets the default payment method, tips and fee
	// hints: {default_method?, tips_enabled?, tip_presets?, fees? (JSON array
	// of {method, percent_bp, fixed_minor} in a string)}.
	TypeSetPaymentSettings = "set_payment_settings"
	// TypeSetSellScreen puts an item among the quick buttons, hides it or
	// takes it off: {item_id, state: "visible"|"hidden"|"removed"}.
	TypeSetSellScreen = "set_sell_screen"
	// TypeStartUpdate asks one till to update itself at its next quiet
	// moment: {device_id}. Any till, device-targeted.
	TypeStartUpdate = "start_update"
	// TypeGenerateMissingSKUs gives every item without an SKU one: {}.
	TypeGenerateMissingSKUs = "generate_missing_skus"
)

// shopSetupTypes are the types Hooks.ShopSetup handles.
var shopSetupTypes = map[string]bool{
	TypeSaveTaxCode: true, TypeSetItemsTaxCode: true, TypeSetOptionTaxCodes: true,
	TypeSetReceiptLogo: true,
	TypeSaveTable:      true, TypeSetTableEnabled: true, TypeSetFloorPlan: true,
	TypeSaveRegister: true, TypeRetireRegister: true, TypeActivateRegister: true,
	TypeTestPrint:          true,
	TypeSetPaymentSettings: true,
	TypeSetSellScreen:      true, TypeGenerateMissingSKUs: true, TypeStartUpdate: true,
	TypeSetPrinter: true, TypeFindPrinters: true, TypeSetStationPrinter: true, TypeSetItemStations: true,
	TypeFindCardReaders: true, TypeAddCardReader: true, TypeChangeCardReader: true, TypeRemoveCardReader: true,
	TypeSetShopCurrency: true, TypeSetReportStorage: true,
	TypeConnectFiscalProvider: true,
}

// ShopSetupHook applies one shop setup directive and answers the short result
// the cloud shows.
type ShopSetupHook func(ctx context.Context, p ShopSetupPayload) (string, error)

// ShopSetupPayload is a directive's payload with presence-aware readers: an
// absent field reads (nil, true), a present one of the wrong shape (nil,
// false), so a bad edit never passes for a partial one.
type ShopSetupPayload map[string]any

// Str reads a trimmed string field.
func (p ShopSetupPayload) Str(k string) (*string, bool) { return payload(p).optStr(k) }

// Bool reads a boolean field.
func (p ShopSetupPayload) Bool(k string) (*bool, bool) { return payload(p).optBool(k) }

// Int reads a whole-number field.
func (p ShopSetupPayload) Int(k string) (*int64, bool) { return payload(p).optInt(k) }

// ID reads a required id-like field, "" when it is absent or not a string.
func (p ShopSetupPayload) ID(k string) string {
	if s, ok := p.Str(k); ok && s != nil {
		return *s
	}
	return ""
}

type imageFetchKey struct{}

// WithImageFetch gives a handler the check-in's picture download.
func WithImageFetch(ctx context.Context, fetch func(ctx context.Context, sha string) ([]byte, error)) context.Context {
	return context.WithValue(ctx, imageFetchKey{}, fetch)
}

type directiveIDKey struct{}

// WithDirectiveID gives a handler the id of the directive it carries out.
func WithDirectiveID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, directiveIDKey{}, id)
}

// DirectiveID is the value of WithDirectiveID, "" outside a directive.
func DirectiveID(ctx context.Context) string {
	id, _ := ctx.Value(directiveIDKey{}).(string)
	return id
}

// FetchImage downloads a picture my. stored for this shop and checks it hashes
// to sha. An unreachable cloud leaves the message pending, as for a catalogue
// image.
func FetchImage(ctx context.Context, sha string) ([]byte, error) {
	fetch, _ := ctx.Value(imageFetchKey{}).(func(ctx context.Context, sha string) ([]byte, error))
	if fetch == nil {
		return nil, errors.New("this till cannot download pictures right now; save the change again to retry")
	}
	return fetch(ctx, sha)
}

func applyShopSetup(ctx context.Context, d directive, hooks Hooks) (status, msg string) {
	hook := hooks.ShopSetup[d.Type]
	if hook == nil {
		return "failed", d.Type + " is not supported on this till"
	}
	ctx = WithDirectiveID(WithImageFetch(ctx, hooks.fetchCatalogImage), d.ID)
	msg, err := hook(ctx, ShopSetupPayload(d.Payload))
	if err != nil {
		noteReason(ctx, err)
		return "failed", err.Error()
	}
	if msg == "" {
		msg = "done"
	}
	return "applied", msg
}
