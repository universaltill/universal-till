package shopoverrides

// internal/data registers the real keys from the registry; this leaf package's
// own tests register the original five plus the customers switch.
func init() {
	RegisterTemplateDefaultKeys([]string{"sale.order_type_prompt", "sale.display_no_scheme", "sale.browsing_mode", "pos.allow_negative_inventory", "sell.ask_staff", "customers.cashier_quick_add"})
}
