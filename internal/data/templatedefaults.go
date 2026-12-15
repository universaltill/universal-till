package data

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/universaltill/universal-till/internal/shopoverrides"
	"github.com/universaltill/universal-till/internal/shoptemplate"
)

// The shop-type defaultable settings (audit 2026-12-12, ut-docs#8122). One
// table says which registry keys a shop type may default, how the admin groups
// them and how it words an enum's options. Everything else the admin needs (the
// label, the help, the type, the bounds, the on/off spelling) is already in the
// registry entry itself. A key is only ever added here after it was read in
// code: the unverified candidates of the audit (receipt.*, printer.auto_print,
// printer.voucher_slip, pos.zero_total_completes, reports.business_day_start,
// printer.receipt_policy (per device)) stay out until they have a registry entry
// and an owner decision.
//
// Defaultable means: tier normal, not secret, shop-wide, outside the denied
// families, and a value check exists (bool, enum or int). TestTemplateDefaults*
// enforces it.

// TemplateDefaultMinTillVersion is the first till release that honours the
// defaultable flag for every flagged key (an older till ignores a default for a
// key it does not know: a quiet no-op, never an error). The next release after
// v0.39.0; change it and regenerate the artefact if the release is cut
// differently.
const TemplateDefaultMinTillVersion = "0.40.0"

type templateDefaultMeta struct {
	group   string
	options map[string]string
}

var templateDefaultTable = map[string]templateDefaultMeta{
	KeyAllowNegativeInventory: {group: "settings.group.stock"},
	KeyAskStaff:               {group: "settings.group.sell_screen"},
	KeyCashierQuickAdd:        {group: "settings.group.sell_screen"},
	OrderTypePromptModeKey: {group: "settings.group.orders", options: map[string]string{
		OrderTypePromptModeTop:        "settings.order_type_prompt.mode_top",
		OrderTypePromptModeBeforeItem: "settings.order_type_prompt.mode_before_item",
		OrderTypePromptModeAtPay:      "settings.order_type_prompt.mode_at_pay",
		OrderTypePromptModeOff:        "settings.order_type_prompt.mode_off",
	}},
	SaleDisplayNoSchemeKey: {group: "settings.group.orders", options: map[string]string{
		DisplayNoSchemeTradingPeriodReset: "settings.order_no.scheme_trading_period_reset",
		DisplayNoSchemeLifetimeNoReset:    "settings.order_no.scheme_lifetime_no_reset",
	}},
	"sale.browsing_mode": {group: "settings.group.sell_screen", options: map[string]string{
		"category_tabs":    "settings.sell_screen.browsing_mode_category_tabs",
		"all_filter_chips": "settings.sell_screen.browsing_mode_all_filter_chips",
		"strip_overflow":   "settings.sell_screen.browsing_mode_strip_overflow",
	}},
	"kiosk.idle_reset_seconds":            {group: "settings.group.kiosk"},
	CatalogImportBarcodeFromSKUDefaultKey: {group: "settings.group.catalog"},
	CatalogPrePackUnitPriceEnabledKey:     {group: "settings.group.catalog"},
	"receipt.show_sku":                    {group: "settings.group.receipt"},
	"receipt.show_staff":                  {group: "settings.group.receipt"},
	"receipt.show_customer":               {group: "settings.group.receipt"},
	"receipt.show_barcode":                {group: "settings.group.receipt"},
	"receipt.show_logo":                   {group: "settings.group.receipt"},
	"receipt.logo_align": {group: "settings.group.receipt", options: map[string]string{
		"left": "designer.receipt.logo_left", "center": "designer.receipt.logo_center", "right": "designer.receipt.logo_right"}},
	"reports.business_day_start":    {group: "settings.group.reports"},
	"theme":                         {group: "settings.group.appearance"},
	"notifications.enabled":         {group: "settings.group.notifications"},
	"reports.eod_enabled":           {group: "settings.group.reports"},
	"reports.eod_article_print_cap": {group: "settings.group.reports"},
	"reports.eod_article_print_mode": {group: "settings.group.reports", options: map[string]string{
		"all": "reports.eod.article_print_mode.all", "capped": "reports.eod.article_print_mode.capped", "off": "reports.eod.article_print_mode.off"}},
	"backup.retention_days":         {group: "settings.group.backup"},
	"delivery.sound":                {group: "settings.group.delivery", options: map[string]string{"on": "settings.delivery.sound_on", "off": "delivery.sound.mute"}},
	"delivery.unmapped_policy":      {group: "settings.group.delivery", options: map[string]string{"reject": "settings.delivery.unmapped.reject", "placeholder": "settings.delivery.unmapped.placeholder"}},
	"registers.auto_retire_enabled": {group: "settings.group.tills"},
	"registers.auto_retire_days":    {group: "settings.group.tills"},
	"printer.voucher_slip":          {group: "settings.group.printing"},
	"printer.receipt_policy": {group: "settings.group.printing", options: map[string]string{
		"always": "settings.printer.receipt_policy.always", "ask": "settings.printer.receipt_policy.ask", "never": "settings.printer.receipt_policy.never"}},
	BarcodeEnabledSymbologiesKey: {group: "settings.group.scanning"},
	"receipt.show_tracking_qr":   {group: "settings.group.receipt"},
}

// withTemplateDefaults marks the registry entries of templateDefaultTable.
// A table key with no registry entry is a programming error: it panics at
// start-up rather than silently dropping a default.
func withTemplateDefaults(list []AgentSetting) []AgentSetting {
	seen := map[string]bool{}
	for i := range list {
		m, ok := templateDefaultTable[list[i].Key]
		if !ok {
			continue
		}
		list[i].TemplateDefault, list[i].GroupKey, list[i].OptionLabelKeys = true, m.group, m.options
		seen[list[i].Key] = true
	}
	for k := range templateDefaultTable {
		if !seen[k] {
			panic(fmt.Sprintf("data: templateDefaultTable key %q has no registry entry", k))
		}
	}
	return list
}

// deniedDefaultPrefixes are the families no shop type may default, whatever the
// registry says (ADR-0190 decision 5, ADR-0254 decision 3): defence in depth
// under the flag. shoptemplate.IsDeniedSeedKey is the same list plus
// seedDenyPrefixes; this adds the three ADR-0254 families.
var deniedDefaultPrefixes = []string{"invoice.", "store.", "marketplace."}

// SeedRulesFromRegistry derives the value rule of every defaultable entry:
// a bool takes its on and off spelling (both), an enum its options, an int its
// min..max. An entry that is flagged but has no usable check, is not tier
// normal, is secret, or is in a denied family is left out (and fails the data
// test), so the flag cannot widen the whitelist by accident.
func SeedRulesFromRegistry(entries []AgentSetting) map[string]shoptemplate.SeedRule {
	out := map[string]shoptemplate.SeedRule{}
	for _, s := range entries {
		if !s.TemplateDefault || s.Tier != SettingTierNormal || s.Secret || shoptemplate.IsDeniedSeedKey(s.Key) {
			continue
		}
		denied := false
		for _, p := range deniedDefaultPrefixes {
			if strings.HasPrefix(s.Key, p) {
				denied = true
			}
		}
		if denied {
			continue
		}
		switch s.Type {
		case SettingTypeBool:
			if s.On != "" && s.Off != "" {
				out[s.Key] = shoptemplate.SeedRule{Values: []string{s.On, s.Off}, Default: s.Default}
			}
		case SettingTypeEnum:
			if len(s.Options) > 0 {
				out[s.Key] = shoptemplate.SeedRule{Values: append([]string(nil), s.Options...), Default: s.Default}
			}
		case SettingTypeInt:
			out[s.Key] = shoptemplate.SeedRule{Int: true, Min: s.Min, Max: s.Max, Default: s.Default}
		case SettingTypeList:
			if len(s.Options) > 0 && s.Default != "" {
				out[s.Key] = shoptemplate.SeedRule{JSONList: append([]string(nil), s.Options...), Default: s.Default}
			}
		case SettingTypeText:
			if s.Pattern != "" {
				out[s.Key] = shoptemplate.SeedRule{Pattern: s.Pattern, Default: s.Default}
			}
		}
	}
	return out
}

func init() {
	rules := SeedRulesFromRegistry(AgentSettings)
	shoptemplate.RegisterSeedRules(rules)
	keys := make([]string, 0, len(rules))
	for k := range rules {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	overrideKeys := make([]string, 0, len(keys))
	for _, k := range keys {
		if !shoptemplate.IsPerTillSeedKey(k) { // the theme is per till and outside the override model
			overrideKeys = append(overrideKeys, k)
		}
	}
	shopoverrides.RegisterTemplateDefaultKeys(overrideKeys)
}

// ShopTypeTemplateVersion versions the FIXED key set every shop type carries
// (owner 2026-12-13): the same keys for every shop and every type, only the
// values differ. Bump it when a key is added or removed. A till or cloud given
// a template of another version applies the keys it knows and ignores the rest.
const ShopTypeTemplateVersion = 1

// TemplateKeys is the fixed, sorted key set of the template (every defaultable
// registry key).
func TemplateKeys() []string {
	keys := shoptemplate.SeedKeys()
	sort.Strings(keys)
	return keys
}

// ShopTypeMatrix is the full template: for every shop type, an explicit value
// for every template key, the type's own seed where its template differs and
// the registry default otherwise. It is the offline fallback of the till
// (SeedShopTypeDefaults) and the source the cloud seed is generated from
// (docs/shop-type-defaults-matrix.json).
func ShopTypeMatrix() (map[string]map[string]string, error) {
	seeds, err := shoptemplate.SeedDefaults()
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]string{}
	for typ, kv := range seeds {
		m := map[string]string{}
		for _, k := range TemplateKeys() {
			r, _ := shoptemplate.SeedRuleFor(k)
			m[k] = r.Default
		}
		for k, v := range kv {
			if _, ok := m[k]; ok {
				m[k] = v
			}
		}
		out[typ] = m
	}
	return out, nil
}

// defaultBarcodeSymbologiesJSON is the stored shape of the barcode type list a
// shop that never opened the checklist runs with.
func defaultBarcodeSymbologiesJSON() string {
	b, _ := json.Marshal(DefaultEnabledBarcodeSymbologyIDs())
	return string(b)
}
