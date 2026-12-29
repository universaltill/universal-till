package db

// The reimport manifest (ut-docs#8154, ADR-0257 decision 2): every table of
// this build's schema, with a class, its money columns and a parents-first
// order. Data only: no SQL, no behaviour. The repair engine (reimport,
// verifyAgainst) reads it; TestReimportManifest_* keep it complete.
//
// A migration that creates, drops or renames a table edits this file in the
// same PR, or those tests fail. Moving a table into or out of immutable is a
// reviewed change (TestReimportManifest_ImmutableExactSet pins the exact set).
//
// Class rules, first match wins:
//  1. derived: the till rebuilds the rows itself, offline, with nothing lost.
//     Today only schema_migrations and schema_lineage (keptFromBuild: a repair
//     keeps this build's rows). In doubt, mutable: a wrong "derived" loses
//     data. Outboxes, sync cursors, replica copies from peers and marketplace
//     caches are mutable: rebuilding them needs the network or a peer.
//  2. immutable: sales, payment, tax, refund, receipt, Z, fiscal, number-series,
//     reset-archive and audit evidence, written once and kept for the record.
//  3. secret: a credential, verifier, key, token, salt or sealed secret column,
//     even beside ordinary data. Names only here, never values.
//  4. mutable: everything else (catalogue, customers, config, staff, stock).
//
// money lists the INTEGER minor-unit columns (ADR-0257 decision 2: their sums
// must be equal after a repair). Basis-point rates, flags, quantities and
// kind-dependent values (sale_discounts.value, promotions.value are a percent
// or an amount by type) are not money.
//
// The slice ORDER is the copy order: a table comes after every table its
// foreign keys name (self-references excepted: categories, invoices,
// sale_lines). Plugin databases (internal/db/plugindb) are separate files and
// not part of this schema.

type tableClass string

const (
	classImmutable tableClass = "immutable" // evidence: copied byte for byte; a column-set drift stops the repair
	classMutable   tableClass = "mutable"   // shop data: copied by column name, INSERT OR REPLACE
	classDerived   tableClass = "derived"   // the till rebuilds it alone, offline, nothing lost
	classSecret    tableClass = "secret"    // holds a credential or key: copied opaque, never logged
)

type manifestEntry struct {
	name          string
	class         tableClass
	money         []string // INTEGER minor-unit columns
	keptFromBuild bool     // a repair keeps this build's rows (derived only)
}

// reimportManifest lists every table of this build's schema in parents-first order.
var reimportManifest = []manifestEntry{
	{name: "brands", class: classMutable},
	{name: "card_readers", class: classMutable},
	{name: "card_reader_credentials", class: classSecret},
	{name: "categories", class: classMutable},
	{name: "channel_orders", class: classMutable, money: []string{"shipping_minor", "order_discount_minor", "tax_added_minor", "refund_total_minor", "total_minor", "tip_minor"}},
	{name: "channel_order_actions", class: classMutable},
	{name: "channel_order_lines", class: classMutable, money: []string{"unit_price_minor", "discount_line_minor"}},
	{name: "cleared_baskets", class: classMutable, money: []string{"total_minor"}},
	{name: "cloud_apply_failures", class: classMutable},
	{name: "cloud_links", class: classMutable},
	{name: "cloud_links_sync_version", class: classMutable},
	{name: "cloud_outbox", class: classMutable},
	{name: "cloud_outbox_suppress", class: classMutable},
	{name: "cloud_retired", class: classMutable},
	{name: "country_settings", class: classMutable},
	{name: "customer_erasure_hashes", class: classSecret},
	{name: "customer_cloud_refusals", class: classMutable},
	{name: "customer_cloud_requests", class: classMutable},
	{name: "customer_cloud_tombstones", class: classMutable},
	{name: "customer_import_salt", class: classSecret},
	{name: "customers", class: classMutable},
	{name: "customer_address", class: classMutable},
	{name: "customer_visit_notes", class: classMutable},
	{name: "delivery_signals", class: classMutable},
	{name: "demo_instance", class: classMutable},
	{name: "directive_results", class: classMutable},
	{name: "fiscal_cashier_numbers", class: classImmutable},
	{name: "fiscal_device_receipts", class: classImmutable},
	{name: "fiscal_order_starts", class: classImmutable},
	{name: "fiscal_other_receipts", class: classImmutable},
	{name: "fiscal_receipt_evidence", class: classImmutable},
	{name: "fiscal_sign_journal", class: classImmutable, money: []string{"amount_minor"}},
	{name: "fiscal_sign_starts", class: classImmutable},
	{name: "fiscal_signing_outages", class: classImmutable},
	{name: "fiscal_tse_reconciled_signatures", class: classImmutable},
	{name: "fiscal_tse_signatures", class: classImmutable},
	{name: "gallery_file_state", class: classMutable},
	{name: "guest_order_results", class: classMutable, money: []string{"total_minor"}},
	{name: "online_orders", class: classMutable, money: []string{"quoted_minor", "total_minor"}},
	{name: "held_sales_tombstones", class: classMutable},
	{name: "import_source_links", class: classMutable},
	{name: "issue_reports_sent", class: classMutable},
	{name: "tax_codes", class: classImmutable},
	{name: "item_modifier_groups", class: classMutable},
	{name: "category_modifier_group_links", class: classMutable},
	{name: "item_modifier_options", class: classMutable, money: []string{"price_delta_minor"}},
	{name: "kitchen_stations", class: classMutable},
	{name: "category_station_routes", class: classMutable},
	{name: "mirror_closes", class: classMutable},        // sales-mirror:allow manifest entry (table name only, no query; ADR-0257)
	{name: "mirror_sale_arrivals", class: classMutable}, // sales-mirror:allow manifest entry (table name only, no query; ADR-0257)
	{name: "mirror_sales", class: classMutable, money: []string{"subtotal", "discount_total", "tax_total", "total", "rounding", "service_charge_amount", "voucher_issue_total"}}, // sales-mirror:allow manifest entry (table name only, no query; ADR-0257)
	{name: "mirror_payments", class: classMutable, money: []string{"amount", "change_given", "tip_amount"}},                                                                      // sales-mirror:allow manifest entry (table name only, no query; ADR-0257)
	{name: "mirror_sale_charges", class: classMutable, money: []string{"amount_minor"}},                                                                                          // sales-mirror:allow manifest entry (table name only, no query; ADR-0257)
	{name: "mirror_sale_discounts", class: classMutable, money: []string{"amount"}},                                                                                              // sales-mirror:allow manifest entry (table name only, no query; ADR-0257)
	{name: "mirror_sale_lines", class: classMutable, money: []string{"unit_price", "line_discount", "tax_amount", "total_before_tax", "total_after_tax"}},                        // sales-mirror:allow manifest entry (table name only, no query; ADR-0257)
	{name: "mirror_sale_line_modifiers", class: classMutable, money: []string{"price_delta_minor"}},                                                                              // sales-mirror:allow manifest entry (table name only, no query; ADR-0257)
	{name: "mirror_sale_links", class: classMutable},                                                                                                                             // sales-mirror:allow manifest entry (table name only, no query; ADR-0257)
	{name: "mirror_state", class: classMutable},                                                                                                                                  // sales-mirror:allow manifest entry (table name only, no query; ADR-0257)
	{name: "no_sale_events", class: classMutable},
	{name: "notifications", class: classMutable},
	{name: "number_series", class: classImmutable},
	{name: "option_sets", class: classMutable},
	{name: "option_set_values", class: classMutable},
	{name: "order_no_issued", class: classImmutable},
	{name: "order_status_events", class: classMutable},
	{name: "payee_kept_local", class: classMutable},
	{name: "payment_attempts", class: classMutable, money: []string{"amount_minor"}},
	{name: "payment_leg_journal", class: classImmutable, money: []string{"amount_minor", "tip_minor"}},
	{name: "payment_methods", class: classMutable},
	{name: "peer_closes", class: classMutable}, // sales-mirror:allow manifest entry (table name only, no query; ADR-0257)
	{name: "pending_pairings", class: classSecret},
	{name: "permission_actions", class: classMutable},
	{name: "plugin_catalog", class: classMutable},
	{name: "plugin_handover", class: classMutable},
	{name: "plugin_install_status", class: classMutable},
	{name: "plugin_record_inbox", class: classMutable},
	{name: "plugin_record_outbox", class: classMutable},
	{name: "plugin_cloud_snapshot", class: classMutable},        // ut-docs#8637: an upload queue (needs the cloud to rebuild)
	{name: "plugin_cloud_snapshot_switch", class: classMutable}, // ut-docs#8637: switch-off deletes owed (ADR-0270 section 5)
	{name: "plugin_revoked_releases", class: classMutable},
	{name: "plugin_snapshot", class: classMutable},
	{name: "plugin_storage", class: classSecret},
	{name: "plugins", class: classMutable},
	{name: "plugin_entries", class: classMutable},
	{name: "plugin_hooks", class: classMutable},
	{name: "plugin_markets", class: classMutable},
	{name: "plugin_permissions", class: classMutable},
	{name: "plugin_provides", class: classMutable},
	{name: "plugin_schedules", class: classMutable},
	{name: "plugin_settings", class: classSecret},
	{name: "promotions", class: classMutable},
	{name: "promotions_cloud_uploads", class: classMutable},
	{name: "refund_attempts", class: classImmutable},
	{name: "refund_leg_choices", class: classImmutable},
	{name: "refund_leg_refunds", class: classImmutable, money: []string{"amount"}},
	{name: "report_archive", class: classImmutable},
	// report_definitions: report specs delivered as data (ut-docs#7947); the
	// feed can refetch them, but not offline, so mutable.
	{name: "report_definitions", class: classMutable},
	{name: "reset_batches", class: classImmutable},
	{name: "age_verifications_archive", class: classImmutable},
	{name: "cleared_baskets_archive", class: classImmutable, money: []string{"total_minor"}},
	{name: "invoices_archive", class: classImmutable, money: []string{"net_total", "tax_total", "gross_total"}},
	{name: "no_sale_events_archive", class: classImmutable},
	{name: "payments_archive", class: classImmutable, money: []string{"amount", "change_given", "tip_amount"}},
	{name: "roles", class: classMutable},
	{name: "role_permissions", class: classMutable},
	{name: "sale_charges_archive", class: classImmutable, money: []string{"amount_minor"}},
	{name: "sale_customer_address", class: classMutable},
	{name: "sale_discounts_archive", class: classImmutable, money: []string{"amount"}},
	{name: "sale_line_modifiers_archive", class: classImmutable, money: []string{"price_delta_minor"}},
	{name: "sale_lines_archive", class: classImmutable, money: []string{"unit_price", "line_discount", "tax_amount", "total_before_tax", "total_after_tax"}},
	{name: "sale_links_archive", class: classImmutable},
	{name: "sales_aggregate_uploads", class: classMutable},
	{name: "day_record_uploads", class: classMutable},
	{name: "fiscal_export_uploads", class: classMutable},
	{name: "sales_journal_uploads", class: classMutable},
	{name: "sales_mirror_acks", class: classMutable}, // sales-mirror:allow manifest entry (table name only, no query; ADR-0257)
	{name: "sales_mirror_log", class: classMutable},  // sales-mirror:allow manifest entry (table name only, no query; ADR-0257)
	{name: "sales_pushed", class: classMutable},
	{name: "schema_lineage", class: classDerived, keptFromBuild: true},
	{name: "schema_migrations", class: classDerived, keptFromBuild: true},
	{name: "sell_screen_version", class: classMutable},
	{name: "setting_change_log", class: classMutable},
	{name: "setting_meta", class: classMutable},
	{name: "settings", class: classSecret},
	{name: "shifts_archive", class: classImmutable, money: []string{"opening_cash", "closing_cash", "expected_cash", "new_float"}},
	{name: "shop_type_default", class: classMutable},
	{name: "shrinkage_events_archive", class: classImmutable, money: []string{"unit_price_minor", "extended_value_minor"}},
	{name: "staff", class: classMutable},
	{name: "stock_locations", class: classMutable},
	{name: "registers", class: classMutable},
	{name: "register_devices", class: classMutable},
	{name: "stock_movements_archive", class: classImmutable, money: []string{"cost_price"}},
	{name: "stock_upload_outbox", class: classMutable},
	{name: "stock_upload_state", class: classMutable},
	{name: "sync_admin_version", class: classMutable},
	{name: "sync_asset_ledger", class: classMutable},
	{name: "sync_journal_quarantine", class: classMutable},
	{name: "sync_journal_failures", class: classMutable},
	// guest_token is the table QR bearer token (migration 076).
	{name: "tables", class: classSecret},
	{name: "held_sales", class: classMutable, money: []string{"total_minor"}},
	{name: "held_sales_archive", class: classImmutable, money: []string{"total_minor"}},
	{name: "kiosk_counter_orders", class: classMutable},
	{name: "sales_archive", class: classImmutable, money: []string{"subtotal", "discount_total", "tax_total", "total", "rounding", "service_charge_amount", "voucher_issue_total"}},
	{name: "table_claims", class: classMutable},
	{name: "tags", class: classMutable},
	{name: "items", class: classMutable, money: []string{"base_price", "cost_price"}},
	{name: "item_barcodes", class: classMutable},
	{name: "item_images", class: classMutable},
	{name: "item_modifier_group_links", class: classMutable},
	{name: "item_modifier_group_opt_outs", class: classMutable},
	{name: "item_option_sets", class: classMutable},
	{name: "item_photo_outbox", class: classMutable},
	{name: "item_station_routes", class: classMutable},
	{name: "item_tags", class: classMutable},
	{name: "item_variants", class: classMutable, money: []string{"price", "cost_price"}},
	{name: "inventory", class: classMutable},
	{name: "item_variant_options", class: classMutable},
	{name: "price_history", class: classMutable, money: []string{"price"}},
	{name: "related_items", class: classMutable},
	{name: "shortcut_buttons", class: classMutable},
	{name: "shrinkage_events", class: classMutable, money: []string{"unit_price_minor", "extended_value_minor"}},
	{name: "till_capabilities", class: classMutable},
	{name: "till_change_events", class: classMutable},
	{name: "tills", class: classSecret},
	{name: "till_tls_pinned", class: classMutable},
	{name: "translation_overrides", class: classMutable},
	{name: "unsigned_sales_dispatch", class: classMutable},
	{name: "users", class: classSecret},
	{name: "audit_log", class: classImmutable},
	{name: "sales", class: classImmutable, money: []string{"subtotal", "discount_total", "tax_total", "total", "rounding", "service_charge_amount", "voucher_issue_total"}},
	{name: "age_verifications", class: classMutable},
	{name: "invoices", class: classImmutable, money: []string{"net_total", "tax_total", "gross_total"}},
	{name: "payments", class: classImmutable, money: []string{"amount", "change_given", "tip_amount"}},
	{name: "sale_charges", class: classImmutable, money: []string{"amount_minor"}},
	{name: "sale_lines", class: classImmutable, money: []string{"unit_price", "line_discount", "tax_amount", "total_before_tax", "total_after_tax"}},
	{name: "sale_discounts", class: classImmutable, money: []string{"amount"}},
	{name: "sale_line_modifiers", class: classImmutable, money: []string{"price_delta_minor"}},
	{name: "sale_links", class: classImmutable},
	{name: "sessions", class: classSecret},
	{name: "shifts", class: classMutable, money: []string{"opening_cash", "closing_cash", "expected_cash", "new_float"}},
	{name: "stock_movements", class: classMutable, money: []string{"cost_price"}},
	{name: "user_display_settings", class: classMutable},
	{name: "variant_barcodes", class: classMutable},
	{name: "vouchers", class: classMutable, money: []string{"original_amount", "balance"}},
	{name: "voucher_transactions", class: classImmutable, money: []string{"amount"}},
	{name: "worker_allocations", class: classMutable, money: []string{"amount_minor"}},
	{name: "worker_allocations_archive", class: classImmutable, money: []string{"amount_minor"}},
	{name: "yuzde_usulu_pool_collections", class: classMutable, money: []string{"amount_minor"}},
	{name: "yuzde_usulu_pool_collections_archive", class: classImmutable, money: []string{"amount_minor"}},
}

// manifestNames returns the tables of one class in manifest order (a fresh slice).
func manifestNames(c tableClass) []string {
	var out []string
	for _, e := range reimportManifest {
		if e.class == c {
			out = append(out, e.name)
		}
	}
	return out
}

func keptFromBuildSet() map[string]bool {
	m := map[string]bool{}
	for _, e := range reimportManifest {
		if e.keptFromBuild {
			m[e.name] = true
		}
	}
	return m
}
