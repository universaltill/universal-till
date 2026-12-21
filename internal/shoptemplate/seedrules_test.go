package shoptemplate

import "github.com/universaltill/universal-till/internal/shopoverrides"

// internal/data registers the real rules from the till settings registry; this
// package cannot import it (cycle), so its own tests register a stand-in with
// the same shape (bool on/off both valid, enum options, int bounds).
func init() {
	boolTF := SeedRule{Values: []string{"true", "false"}}
	RegisterSeedRules(map[string]SeedRule{
		"sale.order_type_prompt":              {Values: []string{"top", "before_item", "at_pay", "off"}},
		"sale.display_no_scheme":              {Values: []string{"trading_period_reset", "lifetime_no_reset"}},
		"sale.browsing_mode":                  {Values: []string{"category_tabs", "all_filter_chips", "strip_overflow"}},
		"pos.allow_negative_inventory":        boolTF,
		"sell.ask_staff":                      boolTF,
		"customers.cashier_quick_add":         boolTF,
		"kiosk.idle_reset_seconds":            {Int: true, Min: 0, Max: 600},
		"catalog_pre_pack_unit_price_enabled": {Values: []string{"1", "0"}},
		"receipt.show_tracking_qr":            {Values: []string{"true", "false"}},
	})
	shopoverrides.RegisterTemplateDefaultKeys([]string{"sale.order_type_prompt", "sale.display_no_scheme", "sale.browsing_mode", "pos.allow_negative_inventory", "sell.ask_staff", "customers.cashier_quick_add", "kiosk.idle_reset_seconds", "catalog_pre_pack_unit_price_enabled", "receipt.show_tracking_qr"})
}
