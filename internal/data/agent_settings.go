package data

import (
	"context"
	"database/sql"
	"github.com/universaltill/universal-till/catimport/barcode"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/universaltill/universal-till/internal/buildinfo"
)

// The AI-agent settings catalogue (ADR-0153 Decision 3 and Decision 1,
// ut-docs#4129). One entry per setting the Settings screen shows as a
// shop-wide region: how the assistant describes it (the screen's own locale
// keys, so the words match what the operator sees), where it lives
// (a deep link to the card) and, only for an explicit short list, whether
// the assistant may change it through settings.set.v1.
//
// Fail closed in both directions:
//   - a key is writable only if its entry says so AND names the audit
//     action the manual screen writes; everything else (fiscal, tax,
//     payment providers, secrets, users, PINs, roles, plugin install,
//     update channel, cloud pairing, AI settings) is never writable;
//   - a value is readable only if the entry says so (ReadValue); a secret
//     or personal-data setting never is.
//
// The pages package test TestAgentSettingsCatalogue_CoversEverySettingsRegion
// fails when a Settings region has no entry, so coverage cannot drift.
// The catalogue is also the typed registry of ut-docs#5349: see
// settings_registry.go.

// AgentSetting kinds.
const (
	AgentSettingBool = "bool"
	AgentSettingText = "text"
)

// AgentSetting is one catalogue entry.
type AgentSetting struct {
	// Key is the settings-table key.
	Key string
	// Region is the Settings card id (web/ui/pages/settings.html), the
	// anchor of the deep link /settings#<region>.
	Region string
	// LabelKey and HintKey are core locale keys the Settings screen shows.
	// HintKey may be empty when the screen has no help line.
	LabelKey, HintKey string
	Kind              string
	// ReadValue: the current value may be shown to the assistant.
	ReadValue bool
	// Writable: settings.set.v1 may change it (bool kind only for now).
	// Needs Audit, On and Off.
	Writable bool
	// Audit is the audit action the manual screen writes for this key.
	Audit string
	// On and Off are how a bool is stored. Default is the stored spelling
	// the key reads as when unset.
	On, Off, Default string

	// Registry fields (ut-docs#5349, settings_registry.go).
	//
	// Type is bool|int|enum|text|list; Kind stays the two-valued view the
	// assistant's describe tool uses.
	Type string
	// Tier is the risk tier (normal|sensitive|secret|never); every entry
	// must have one.
	Tier string
	// Secret marks a value that must never leave the till: reports say only
	// set / not set. A secret entry has tier secret.
	Secret bool
	// Min, Max (inclusive) and Unit bound an int; Options is the closed
	// value set of an enum (empty: the set is dynamic, such as installed
	// languages, and validated by a special rule).
	Min, Max int
	Unit     string
	Options  []string
	// MinTillVersion is the first till release that carries the entry; ""
	// means it predates the registry (every slice-1 entry: the keys have
	// been settable since ut-docs#2289/#3390). Only a NEW entry sets it.
	MinTillVersion string
	// RemoteWritable: the cloud's set_till_setting directive may change it
	// (tier normal or sensitive only, see RemoteWritableKeysOf). Independent
	// of Writable, which is the on-till agent's switch (ADR-0153 Decision 3).
	RemoteWritable bool
	// Page is the deep link when the setting is not on /settings (Region is
	// then only a label).
	Page string
	// NotRestorableReason, when set, keeps the entry out of my.'s "restore
	// configuration" plan: the value changes money, legal meaning or stored
	// records, so the owner sets it on the till (design-B RC5, ADR-0175 s15.3).
	// A short English reason for the maintainers; my. shows its own wording
	// ("set on the till"). Never set on a remote-writable entry.
	NotRestorableReason string
	// NeedsAccountLinkOut marks a setting whose Settings card is hidden on
	// the store channels (account link-out is not allowed there, ADR-0194):
	// the assistant's describe tool omits it on those channels
	// (AvailableOnChannel). The registry itself stays channel-independent.
	NeedsAccountLinkOut bool

	// Shop-type defaults (ut-docs#8122, ADR-0254 decision 3; audit 2026-12-12).
	//
	// TemplateDefault flags a key a shop type may default and the shop may
	// override. It replaces the hand-kept seed whitelist: only a registry entry
	// of tier normal, not secret, outside the denied families, shop-wide, with
	// a type that has a value check (bool on/off, enum options, int min..max).
	// The admin lists exactly these keys. See templatedefaults.go.
	TemplateDefault bool
	// GroupKey is the en.json key of the section title the admin groups the
	// key under. OptionLabelKeys maps each enum option to the en.json key of
	// its human label.
	GroupKey        string
	OptionLabelKeys map[string]string
	// Pattern is the regular expression a text value must match (a
	// defaultable text key: the business-day start "HH:MM").
	Pattern string
}

// AvailableOnChannel reports whether the Settings screen shows this setting
// on ch; same predicate as the screen's own card gate (ut-docs#7481).
func (s AgentSetting) AvailableOnChannel(ch buildinfo.InstallChannel) bool {
	return !s.NeedsAccountLinkOut || ch.AccountLinkOutAllowed()
}

// AgentSettings is the catalogue, in Settings-screen order. It is also the
// typed registry (settings_registry.go): add a key here, with a tier, or it
// does not exist for any remote caller.
var AgentSettings = withTemplateDefaults(withNoticeRead([]AgentSetting{
	{Key: KeyAllowNegativeInventory, Region: "settings-stock-tracking",
		LabelKey: "settings.stock_tracking.label", HintKey: "settings.stock_tracking.hint",
		Kind: AgentSettingBool, ReadValue: true, Writable: true,
		Audit: "allow_negative_inventory_changed", On: "true", Off: "false", Default: "false",
		Type: SettingTypeBool, Tier: SettingTierNormal, RemoteWritable: true},
	{Key: CatalogImportBarcodeFromSKUDefaultKey, Region: "settings-catalog-import-barcode-default",
		LabelKey: "settings.catalog_import_barcode_default.label", HintKey: "settings.catalog_import_barcode_default.hint",
		Kind: AgentSettingBool, ReadValue: true, Writable: true,
		Audit: "catalog_import_barcode_default_changed", On: "1", Off: "0", Default: "0",
		Type: SettingTypeBool, Tier: SettingTierNormal, RemoteWritable: true},
	{Key: CatalogPrePackUnitPriceEnabledKey, Region: "settings-catalog-pre-pack-unit-price",
		LabelKey: "settings.catalog_pre_pack_unit_price.label", HintKey: "settings.catalog_pre_pack_unit_price.hint",
		Kind: AgentSettingBool, ReadValue: true, Writable: true,
		Audit: "catalog_pre_pack_unit_price_changed", On: "1", Off: "0", Default: "0",
		Type: SettingTypeBool, Tier: SettingTierNormal, RemoteWritable: true},

	// Not writable by the on-till agent from here on: the assistant
	// describes them and links to the card. RemoteWritable ones are the
	// cloud's set_till_setting set (ut-docs#2289, #3390); the rest are
	// read-only to every remote caller until a later slice gives them a
	// validation rule.
	{Key: "registration.stopped", Region: "settings-privacy",
		LabelKey: "settings.registration.send_usage_facts", HintKey: "settings.registration.stop_help",
		Kind: AgentSettingBool, On: "true", Off: "false",
		Type: SettingTypeBool, Tier: SettingTierSensitive}, // cloud usage facts: a destination decision, shop-wide (ADR-0200 decision 6)
	{Key: "registration.stopped_at", Region: "settings-privacy",
		LabelKey: "settings.registration.send_usage_facts", Kind: AgentSettingText,
		Type: SettingTypeText, Tier: SettingTierNever}, // stamp written with registration.stopped: delivery bookkeeping, not a choice (ut-docs#7740)
	{Key: LocationsAddressEnabledKey, Region: "settings-stock-tracking",
		LabelKey: "settings.locations_address.label", HintKey: "settings.locations_address.hint",
		Kind: AgentSettingBool, On: "true", Off: "false",
		Type: SettingTypeBool, Tier: SettingTierNever}, // shop-wide display switch for the stock-location address (ut-docs#7469, #7639); not remote-writable until a validation rule exists
	{Key: "update.auto_enabled", Region: "settings-update",
		LabelKey: "settings.update.auto_enable", Kind: AgentSettingBool, On: "true", Off: "false", // no value: unset means ON on a main till, which only the screen's own reader knows
		Type: SettingTypeBool, Tier: SettingTierSensitive}, // changes what code the till runs
	{Key: "payments.default_method", Region: "settings-payments",
		LabelKey: "settings.payments.title", HintKey: "settings.payments.default_help", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeText, Tier: SettingTierSensitive},
	// Cashier tip entry at checkout. Unset = on for a service shop, off for
	// every other (common.TipsEnabled), so no registry default is stated.
	// Explain-only: a payments setting, a human click.
	{Key: "payments.tips_enabled", Region: "settings-payments-tips",
		LabelKey: "settings.payments.tips_enabled", HintKey: "settings.payments.tips_help", Kind: AgentSettingBool,
		On: "1", Off: "0",
		Type: SettingTypeBool, Tier: SettingTierSensitive},
	{Key: "payments.tip_presets", Region: "settings-payments-tips",
		LabelKey: "settings.payments.tip_presets", HintKey: "settings.payments.tip_presets_help", Kind: AgentSettingText,
		Default: "10,15,20",
		Type:    SettingTypeText, Tier: SettingTierSensitive},
	// ut-docs#8740: how long the card machine may wait for the customer, in
	// whole minutes (card_wait.go). It changes only a waiting time, never an
	// amount or a provider, so the cloud may write it.
	{Key: CardWaitMinutesKey, Region: "settings-payments-card-wait",
		LabelKey: "settings.payments.card_wait", HintKey: "settings.payments.card_wait_help", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeInt, Tier: SettingTierNormal, RemoteWritable: true,
		Min: CardWaitMinutesMin, Max: CardWaitMinutesMax, Unit: "minutes", Default: "4",
		MinTillVersion: "0.45.1"},
	// ut-docs#8985: shows the plain Card button ("Card (other device)") beside a connected card terminal.
	{Key: PlainCardButtonKey, Region: "settings-payments-plain-card",
		LabelKey: "settings.payments.plain_card", HintKey: "settings.payments.plain_card_help", Kind: AgentSettingBool, ReadValue: true,
		On: "1", Off: "0", Default: "1",
		Type: SettingTypeBool, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: "0.47.0"},
	{Key: SaleDisplayNoSchemeKey, Region: "settings-order-no",
		LabelKey: "settings.order_no.title", HintKey: "settings.order_no.help", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeEnum, Tier: SettingTierNormal, RemoteWritable: true,
		Default: DisplayNoSchemeTradingPeriodReset,
		Options: []string{DisplayNoSchemeTradingPeriodReset, DisplayNoSchemeLifetimeNoReset}},
	{Key: OrderTypePromptModeKey, Region: "settings-order-type-prompt",
		LabelKey: "settings.order_type_prompt.title", HintKey: "settings.order_type_prompt.help", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeEnum, Tier: SettingTierNormal, RemoteWritable: true, Default: OrderTypePromptModeTop,
		Options: []string{OrderTypePromptModeTop, OrderTypePromptModeBeforeItem, OrderTypePromptModeAtPay, OrderTypePromptModeOff}},
	{Key: BarcodeEnabledSymbologiesKey, Region: "settings-barcode",
		LabelKey: "settings.barcode.symbologies_title", HintKey: "settings.barcode.symbologies_help", Kind: AgentSettingText,
		Type: SettingTypeList, Tier: SettingTierNormal, RemoteWritable: true, // JSON id list, ids from the barcode registry
		Default: defaultBarcodeSymbologiesJSON(), Options: barcode.Default().IDs()},
	{Key: "sale.browsing_mode", Region: "settings-sell-screen",
		LabelKey: "settings.sell_screen.browsing_mode_label", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeEnum, Tier: SettingTierNormal, RemoteWritable: true, Default: "category_tabs",
		Options: []string{"category_tabs", "all_filter_chips", "strip_overflow"}},
	// ut-docs#7941: ask which staff member did an item when it is added.
	// Owned by Settings > Staff; registered so a shop template can seed it.
	{Key: KeyAskStaff, Region: "settings-sell-screen",
		LabelKey: "staffroster.ask.title", HintKey: "staffroster.ask.help", Kind: AgentSettingBool, ReadValue: true,
		On: "true", Off: "false", Default: "false",
		Type: SettingTypeBool, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion},
	// ut-docs#8120: a cashier may add a customer at the sale screen. Owned by
	// the Customers page; registered so a service shop template can seed it.
	{Key: KeyCashierQuickAdd, Region: "settings-sell-screen",
		LabelKey: "customers.quickadd.title", HintKey: "customers.quickadd.help", Kind: AgentSettingBool, ReadValue: true,
		On: "true", Off: "false", Default: "false",
		Type: SettingTypeBool, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion},
	{Key: ReportRetentionModeKey, Region: "settings-retention",
		LabelKey: "settings.retention.title", HintKey: "settings.retention.help", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeEnum, Tier: SettingTierSensitive, NotRestorableReason: "shortening it deletes records"}, // shortening it deletes records (ut-docs#3390)
	// ut-docs#2557: explain-only (not Writable) — turning on staff monitoring
	// stays a human click (ADR-0153 Decision 3).
	{Key: CloudStaffBreakdownKey, Region: "settings-cloud-staff",
		LabelKey: "settings.cloud_staff.enable", HintKey: "settings.cloud_staff.help", Kind: AgentSettingBool, On: "true", Off: "false",
		Type: SettingTypeBool, Tier: SettingTierSensitive}, // staff monitoring: a human click, never remote-writable
	// ADR-0176 (ut-docs#5366): per-till notices switch, off by default; on
	// means an extra cloud request, so sensitive and a human click only.
	{Key: "notices.enabled", Region: "settings-notices",
		LabelKey: "settings.notices.enable", HintKey: "settings.notices.help", Kind: AgentSettingBool, On: "true", Off: "false",
		Type: SettingTypeBool, Tier: SettingTierSensitive, NeedsAccountLinkOut: true},
	// Power actions ask for a second factor only when this per-till setting is on.
	{Key: "security.power_pin", Region: "settings-idle-lock",
		LabelKey: "settings.security.power_pin", HintKey: "settings.security.power_pin_help", Kind: AgentSettingText,
		Type: SettingTypeEnum, Tier: SettingTierSensitive, Default: "off", Options: []string{"on", "off"}},
	// ut-docs#2758 (ADR-0115 §3 amendment): off by default. On, the main till
	// nudges linked tills after a user, PIN or role change and an additional
	// till signs a changed user out on the pull. A security behaviour: a
	// human click only.
	{Key: "sync.user_change_nudge", Region: "settings-user-sync",
		LabelKey: "settings.user_sync.enable", HintKey: "settings.user_sync.help", Kind: AgentSettingBool, On: "true", Off: "false", Default: "false",
		Type: SettingTypeBool, Tier: SettingTierSensitive},
	{Key: "invoice.seller_name", Region: "settings-invoice",
		LabelKey: "settings.invoice.title", HintKey: "settings.invoice.help", Kind: AgentSettingText,
		Type: SettingTypeText, Tier: SettingTierSensitive, RemoteWritable: true}, // seller identity
	{Key: "invoice.seller_address", Region: "settings-invoice",
		LabelKey: "settings.invoice.seller_address", HintKey: "settings.invoice.help", Kind: AgentSettingText,
		Type: SettingTypeText, Tier: SettingTierSensitive, RemoteWritable: true}, // seller identity
	{Key: "invoice.seller_vat_no", Region: "settings-invoice",
		LabelKey: "settings.invoice.seller_vat_no", HintKey: "settings.invoice.help", Kind: AgentSettingText,
		Type: SettingTypeText, Tier: SettingTierSensitive, RemoteWritable: true}, // seller identity (tax id)
	{Key: "auth.idle_lock_minutes", Region: "settings-idle-lock",
		LabelKey: "settings.idle_lock.title", HintKey: "settings.idle_lock.help", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeInt, Tier: SettingTierSensitive, RemoteWritable: true, // security: how long an unattended till stays open
		Min: 0, Max: 480, Unit: "minutes", Default: "10"},
	{Key: "kiosk.idle_reset_seconds", Region: "settings-kiosk-idle-reset",
		LabelKey: "settings.kiosk_idle_reset.title", HintKey: "settings.kiosk_idle_reset.help", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeInt, Tier: SettingTierNormal, RemoteWritable: true,
		Min: 0, Max: 600, Unit: "seconds", Default: "60"},
	{Key: "kiosk.payment_mode", Region: "settings-kiosk-payment-mode",
		LabelKey: "settings.kiosk.payment_mode", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeEnum, Tier: SettingTierSensitive, RemoteWritable: true, Default: "kiosk", // payment flow
		Options: []string{"kiosk", "counter"}},
	{Key: "marketplace.telemetry_opt_in", Region: "settings-telemetry",
		LabelKey: "settings.telemetry.enable", Kind: AgentSettingBool, ReadValue: true, On: "true", Off: "false",
		Type: SettingTypeBool, Tier: SettingTierSensitive}, // data leaves the till
	{Key: "store.name", Region: "settings-store-name",
		LabelKey: "settings.store_name.title", HintKey: "settings.store_name.help", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeText, Tier: SettingTierNormal},
	// ADR-0238 (ut-docs#7717, #7720): Settings > Shop details. The town or
	// city is tier 1 (sent with the shop name). The sharing decision and its
	// bookkeeping are tier never: an opt-out is a manager's click on a page
	// that shows the notice, never an agent's or the cloud's write. The seven
	// contact fields are written as one set with that decision
	// (shop_details.go) and are not registry keys.
	// No ReadValue: the city rides the check-in as its own notice-gated
	// `city` key (ADR-0238 d4), never in till_settings.
	{Key: "store.city", Region: "settings-shop-details",
		LabelKey: "setup.country.city_label", HintKey: "settings.shop_details.help", Kind: AgentSettingText,
		Type: SettingTypeText, Tier: SettingTierNormal},
	{Key: "shop.details.sharing", Region: "settings-shop-details",
		LabelKey: "setup.details.share_label", HintKey: "setup.details.share_notice", Kind: AgentSettingText,
		Type: SettingTypeEnum, Tier: SettingTierNever, Options: []string{"on", "off"}},
	{Key: "shop.details.notice_version", Region: "settings-shop-details",
		LabelKey: "setup.details.share_label", Kind: AgentSettingText,
		Type: SettingTypeText, Tier: SettingTierNever},
	{Key: "shop.details.changed_at", Region: "settings-shop-details",
		LabelKey: "setup.details.share_label", Kind: AgentSettingText,
		Type: SettingTypeText, Tier: SettingTierNever},
	{Key: "shop.details.withdraw_pending", Region: "settings-shop-details",
		LabelKey: "setup.details.share_label", Kind: AgentSettingText,
		Type: SettingTypeText, Tier: SettingTierNever},
	{Key: "shop.details.reminder_dismissed_at", Region: "settings-shop-details",
		LabelKey: "shop_details_notice.title", Kind: AgentSettingText,
		Type: SettingTypeText, Tier: SettingTierNever},
	{Key: "store.currency", Region: "settings-currency",
		LabelKey: "settings.currency.title", HintKey: "settings.currency.help", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeText, Tier: SettingTierSensitive, NotRestorableReason: "changes the meaning of every price and report"}, // changes the meaning of every price (ut-docs#3390)
	{Key: "store.currency_display", Region: "settings-currency-display",
		LabelKey: "settings.currency_display.title", HintKey: "settings.currency_display.help", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeEnum, Default: "auto", Options: []string{"auto", "symbol", "code"}, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion}, // display only
	{Key: "store.locale", Region: "settings-language",
		LabelKey: "settings.language.title", HintKey: "settings.language.help", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeEnum, Tier: SettingTierNormal, RemoteWritable: true}, // options: the languages installed on the till
	{Key: "store.staff_locales", Region: "settings-staff-languages",
		LabelKey: "settings.staff_languages.title", HintKey: "settings.staff_languages.help", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeList, Tier: SettingTierNormal, RemoteWritable: true},
	{Key: "shop.type", Region: "settings-shop-type",
		LabelKey: "settings.shop_type.title", HintKey: "settings.shop_type.help", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeText, Tier: SettingTierSensitive, NotRestorableReason: "drives tax and fiscal defaults"}, // drives tax/fiscal defaults (ut-docs#3390)

	// Not on the /settings page: receipt text lives on the receipt designer,
	// the receipt policy on the printer card. Receipt header/footer lines
	// are sensitive: they usually carry the seller's name, address and VAT
	// number (owner default, ut-docs#5349).
	{Key: "printer.receipt_policy", Region: "settings-printer",
		LabelKey: "settings.printer.receipt_policy.title", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeEnum, Tier: SettingTierNormal, RemoteWritable: true, Default: "always", // unset reads as always (legacy auto_print default)
		Options: []string{"always", "ask", "never"}}, // plus the country plugin's allowed subset, checked at write
	{Key: "receipt.show_sku", Region: "receipt-designer", Page: "/receipt-designer",
		LabelKey: "designer.receipt.show_sku", Kind: AgentSettingBool, ReadValue: true,
		On: "true", Off: "false", Default: "false",
		Type: SettingTypeBool, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion},
	{Key: "receipt.show_staff", Region: "receipt-designer", Page: "/receipt-designer",
		LabelKey: "designer.receipt.show_staff", Kind: AgentSettingBool, ReadValue: true,
		On: "true", Off: "false", Default: "false",
		Type: SettingTypeBool, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion},
	{Key: "receipt.show_customer", Region: "receipt-designer", Page: "/receipt-designer",
		LabelKey: "designer.receipt.show_customer", Kind: AgentSettingBool, ReadValue: true,
		On: "true", Off: "false", Default: "false",
		Type: SettingTypeBool, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion},
	{Key: "receipt.show_tax", Region: "receipt-designer", Page: "/receipt-designer",
		// No ReadValue: the assistant never sees a tax key (ADR-0153 Decision 3).
		LabelKey: "designer.receipt.show_tax", Kind: AgentSettingBool,
		On: "true", Off: "false", Default: "true",
		Type: SettingTypeBool, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion},
	{Key: "receipt.show_vat", Region: "receipt-designer", Page: "/receipt-designer",
		LabelKey: "designer.receipt.show_vat", Kind: AgentSettingBool, ReadValue: true,
		On: "true", Off: "false", Default: "true",
		Type: SettingTypeBool, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion},
	{Key: "receipt.show_barcode", Region: "receipt-designer", Page: "/receipt-designer",
		LabelKey: "designer.receipt.show_barcode", Kind: AgentSettingBool, ReadValue: true,
		On: "true", Off: "false", Default: "true",
		Type: SettingTypeBool, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion},
	{Key: "receipt.show_logo", Region: "receipt-designer", Page: "/receipt-designer",
		LabelKey: "designer.receipt.show_logo", Kind: AgentSettingBool, ReadValue: true,
		On: "true", Off: "false", Default: "false",
		Type: SettingTypeBool, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion},
	// ut-docs#908: the order-tracking QR on the receipt. Unset follows the
	// order-type prompt (on unless the prompt is off); a shop type states it.
	{Key: "receipt.show_tracking_qr", Region: "receipt-designer", Page: "/receipt-designer",
		LabelKey: "designer.receipt.show_tracking_qr", Kind: AgentSettingBool, ReadValue: true,
		On: "true", Off: "false", Default: "true",
		Type: SettingTypeBool, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion},
	{Key: "receipt.logo_align", Region: "receipt-designer", Page: "/receipt-designer",
		LabelKey: "designer.receipt.logo_align", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeEnum, Tier: SettingTierNormal, Default: "center",
		Options: []string{"left", "center", "right"}},
	// Where the shop's trading day turns over for reports (HH:MM, unset = midnight).
	{Key: "reports.business_day_start", Region: "settings-reports-business-day", Page: "/reports",
		LabelKey: "reports.business_day_start.label", HintKey: "reports.business_day_start.help", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeText, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion, Default: "00:00",
		Pattern: `^([01][0-9]|2[0-3]):[0-5][0-9]$`},
	// ut-docs#8933: the first day of the week. No Default: unset follows the
	// country (CountryWeekStart), not one fixed day. Not a shop-type template
	// key, which would override the country.
	{Key: ReportsWeekStartKey, Region: "settings-reports-business-day", Page: "/reports",
		LabelKey: "reports.week_start.label", HintKey: "reports.week_start.help", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeEnum, Tier: SettingTierNormal, Options: WeekdayValues, MinTillVersion: "0.48.1"},
	{Key: "theme", Region: "settings-theme", LabelKey: "settings.theme.title", HintKey: "settings.theme.help_per_till", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeText, Tier: SettingTierNormal, Default: "monarch", Pattern: `^[a-z0-9][a-z0-9_-]{0,39}$`},
	{Key: "notifications.enabled", Region: "settings-notices", LabelKey: "settings.notifications.enable", HintKey: "settings.notifications.help", Kind: AgentSettingBool, ReadValue: true,
		On: "true", Off: "false", Default: "false",
		Type: SettingTypeBool, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion},
	// When the day closes by itself (HH:MM, this till's clock). The rule that a
	// change never splits or repeats a day is eodCarryFor (pages/eod_carry.go).
	{Key: "reports.eod_time", Region: "settings-reports-business-day", Page: "/reports", LabelKey: "reports.eod.time.label", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeText, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion,
		Pattern: `^([01][0-9]|2[0-3]):[0-5][0-9]$`},
	{Key: "reports.eod_enabled", Region: "settings-reports-business-day", Page: "/reports", LabelKey: "reports.eod.enabled.label", Kind: AgentSettingBool, ReadValue: true,
		On: "true", Off: "false", Default: "false",
		Type: SettingTypeBool, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion},
	{Key: "reports.eod_article_print_mode", Region: "settings-reports-business-day", Page: "/reports", LabelKey: "reports.eod.article_print.label", HintKey: "reports.eod.article_print.help", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeEnum, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion, Default: "capped",
		Options: []string{"all", "capped", "off"}},
	{Key: "reports.eod_article_print_cap", Region: "settings-reports-business-day", Page: "/reports", LabelKey: "reports.eod.article_print_cap.label", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeInt, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion, Default: "30", Min: 1, Max: 999},
	{Key: "backup.retention_days", Region: "settings-backup", LabelKey: "settings.backup.retention_days", HintKey: "settings.backup.retention_hint", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeInt, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion, Default: "7", Min: 1, Max: 365, Unit: "days"},
	{Key: "delivery.sound", Region: "settings-sell-screen", LabelKey: "delivery.sound", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeEnum, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion, Default: "on",
		Options: []string{"on", "off"}},
	{Key: "delivery.unmapped_policy", Region: "settings-sell-screen", LabelKey: "settings.delivery.unmapped.title", HintKey: "settings.delivery.unmapped.help", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeEnum, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion, Default: "reject",
		Options: []string{"reject", "placeholder"}},
	{Key: "registers.auto_retire_enabled", Region: "settings-tills-this", LabelKey: "settings.registers.auto_retire", HintKey: "registers.auto_retire.hint", Kind: AgentSettingBool, ReadValue: true,
		On: "1", Off: "0", Default: "0",
		Type: SettingTypeBool, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion},
	{Key: "registers.auto_retire_days", Region: "settings-tills-this", LabelKey: "settings.registers.auto_retire_days", HintKey: "registers.auto_retire.hint", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeInt, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion, Default: "30", Min: 7, Max: 365, Unit: "days"},
	{Key: "printer.voucher_slip", Region: "settings-printer", LabelKey: "settings.printer.voucher_slip", HintKey: "settings.printer.voucher_slip_hint", Kind: AgentSettingBool, ReadValue: true,
		On: "true", Off: "false", Default: "false",
		Type: SettingTypeBool, Tier: SettingTierNormal, RemoteWritable: true, MinTillVersion: MoreRemoteMinTillVersion},
	{Key: "receipt.header1", Region: "receipt-designer", Page: "/receipt-designer",
		LabelKey: "designer.receipt.header", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeText, Tier: SettingTierSensitive, RemoteWritable: true},
	{Key: "receipt.header2", Region: "receipt-designer", Page: "/receipt-designer",
		LabelKey: "designer.receipt.header", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeText, Tier: SettingTierSensitive, RemoteWritable: true},
	{Key: "receipt.header3", Region: "receipt-designer", Page: "/receipt-designer",
		LabelKey: "designer.receipt.header", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeText, Tier: SettingTierSensitive, RemoteWritable: true},
	{Key: "receipt.footer", Region: "receipt-designer", Page: "/receipt-designer",
		LabelKey: "designer.receipt.footer", Kind: AgentSettingText, ReadValue: true,
		Type: SettingTypeText, Tier: SettingTierSensitive, RemoteWritable: true},
}))

// AssistantVisible reports whether an assistant (the on-till agent or the
// connector) may be shown or told about this entry's value at all: tier
// normal or sensitive and not a secret. A secret or never entry, or one
// without a tier, never is (ADR-0175 amendment 13.3).
func (s AgentSetting) AssistantVisible() bool {
	return !s.Secret && (s.Tier == SettingTierNormal || s.Tier == SettingTierSensitive)
}

// LookupAgentSetting returns the catalogue entry for key.
func LookupAgentSetting(key string) (AgentSetting, bool) {
	for _, s := range AgentSettings {
		if s.Key == key {
			return s, true
		}
	}
	return AgentSetting{}, false
}

// BoolState interprets a stored value (found=false: unset) as on/off; an
// unset or unparseable value is the entry's default.
func (s AgentSetting) BoolState(raw string, found bool) bool {
	if found {
		if b, err := strconv.ParseBool(strings.TrimSpace(raw)); err == nil {
			return b
		}
	}
	b, _ := strconv.ParseBool(s.Default)
	return b
}

// Stored is the spelling a bool entry is stored as.
func (s AgentSetting) Stored(on bool) string {
	if on {
		return s.On
	}
	return s.Off
}

// rowQuerier is *sql.DB or *sql.Tx.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// AgentSettingRaw reads a key's stored value through db or an open tx.
func AgentSettingRaw(ctx context.Context, q rowQuerier, key string) (string, bool, error) {
	var raw string
	err := q.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&raw)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return raw, true, nil
}

// AgentSettingViewRow is a row of settings.describe.v1: one catalogue entry
// as the assistant sees it. Value is "on"/"off" for a bool or the stored
// text, and only when the entry is ReadValue; a secret has no entry at all.
type AgentSettingViewRow struct {
	Key      string `json:"key"`
	Link     string `json:"link"`
	Label    string `json:"label"`
	Help     string `json:"help,omitempty"`
	Kind     string `json:"kind"`
	Writable bool   `json:"writable"`
	Value    string `json:"value,omitempty"`
}

// agentSettingsText translates a core locale key for the describe view;
// internal/pages installs the till's translator (data cannot import httpx).
var agentSettingsText atomic.Pointer[func(key string) string]

// SetAgentSettingsText installs (nil: removes) the translator and returns
// the previous one, so a test stub can put it back. With none installed the
// view returns the locale keys themselves.
func SetAgentSettingsText(f func(key string) string) (prev func(key string) string) {
	var p *func(key string) string
	if f != nil {
		p = &f
	}
	if old := agentSettingsText.Swap(p); old != nil {
		prev = *old
	}
	return prev
}

const agentSettingValueMax = 200

func runSettingsDescribe(ctx context.Context, db *sql.DB, _ map[string]int) (any, error) {
	tr := func(k string) string { return k }
	if f := agentSettingsText.Load(); f != nil {
		tr = *f
	}
	rows := make([]AgentSettingViewRow, 0, len(AgentSettings))
	ch := buildinfo.CurrentChannel()
	for _, s := range AgentSettings {
		if !s.AvailableOnChannel(ch) {
			continue
		}
		link := "/settings#" + s.Region
		if s.Page != "" {
			link = s.Page
		}
		r := AgentSettingViewRow{Key: s.Key, Link: link, Label: tr(s.LabelKey), Kind: s.Kind, Writable: s.Writable}
		if s.HintKey != "" {
			r.Help = tr(s.HintKey)
		}
		if s.ReadValue && s.AssistantVisible() {
			raw, found, err := AgentSettingRaw(ctx, db, s.Key)
			if err != nil {
				return nil, err
			}
			switch {
			case s.Kind == AgentSettingBool && s.On != "":
				r.Value = "off"
				if s.BoolState(raw, found) {
					r.Value = "on"
				}
			case found:
				r.Value = strings.TrimSpace(raw)
				if len(r.Value) > agentSettingValueMax {
					r.Value = r.Value[:agentSettingValueMax]
				}
			}
		}
		rows = append(rows, r)
	}
	return rows, nil
}
