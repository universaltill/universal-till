package data

import (
	"context"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/shopoverrides"
	"github.com/universaltill/universal-till/internal/shoptemplate"
)

// Every flagged entry is a safe, typed, shop-wide key; the flag can never reach
// money, tax, identity, secrets or a per-device key.
func TestTemplateDefaults_FlaggedEntriesAreSafeAndTyped(t *testing.T) {
	rules := SeedRulesFromRegistry(AgentSettings)
	n := 0
	for _, s := range AgentSettings {
		if !s.TemplateDefault {
			continue
		}
		n++
		if s.Tier != SettingTierNormal || s.Secret {
			t.Errorf("%s: a defaultable key must be tier normal and not secret", s.Key)
		}
		if shoptemplate.IsDeniedSeedKey(s.Key) || strings.HasPrefix(s.Key, "invoice.") || strings.HasPrefix(s.Key, "store.") || strings.HasPrefix(s.Key, "marketplace.") || strings.HasPrefix(s.Key, "display.") || strings.HasPrefix(s.Key, "sync.") || strings.HasPrefix(s.Key, "sales_mirror.") || strings.HasPrefix(s.Key, "delivery.service_") || strings.HasPrefix(s.Key, "printer.address") || strings.HasPrefix(s.Key, "printer.device") || strings.HasPrefix(s.Key, "printer.mode") || strings.HasPrefix(s.Key, "printer.charset") || strings.HasPrefix(s.Key, "printer.drawer") || strings.HasPrefix(s.Key, "printer.kitchen") {
			t.Errorf("%s is in a family no shop type may default (or per device)", s.Key)
		}
		if _, ok := rules[s.Key]; !ok {
			t.Errorf("%s is flagged but has no usable value check (bool on/off, enum options or int bounds)", s.Key)
		}
		if s.GroupKey == "" || s.LabelKey == "" {
			t.Errorf("%s needs a label and a group for the admin", s.Key)
		}
		if s.Type == SettingTypeEnum {
			for _, o := range s.Options {
				if s.OptionLabelKeys[o] == "" {
					t.Errorf("%s: option %q has no label key", s.Key, o)
				}
			}
		}
	}
	overridable := 0
	for k := range templateDefaultTable {
		if shopoverrides.IsTemplateDefault(k) {
			overridable++
		}
	}
	if n != len(templateDefaultTable) || n != overridable+1 { // +1: the per-till theme is outside the override model
		t.Fatalf("flagged %d, table %d, override keys %d: they must agree", n, len(templateDefaultTable), overridable)
	}
}

// The seed whitelist is the registry: the unverified candidates of the audit
// stay out until they are registered and decided.
func TestTemplateDefaults_WhitelistIsTheRegistryAndUnverifiedKeysStayOut(t *testing.T) {
	for _, k := range []string{"pos.allow_negative_inventory", "sell.ask_staff", "customers.cashier_quick_add", "sale.order_type_prompt", "sale.display_no_scheme", "sale.browsing_mode", "kiosk.idle_reset_seconds", CatalogImportBarcodeFromSKUDefaultKey, CatalogPrePackUnitPriceEnabledKey, "receipt.show_sku", "receipt.show_staff", "receipt.show_customer", "receipt.show_barcode", "receipt.show_logo", "receipt.logo_align", "reports.business_day_start", "receipt.show_tracking_qr", "theme", "notifications.enabled", "reports.eod_enabled", "reports.eod_article_print_mode", "reports.eod_article_print_cap", "backup.retention_days", "delivery.sound", "delivery.unmapped_policy", "registers.auto_retire_enabled", "registers.auto_retire_days", "printer.voucher_slip", "printer.receipt_policy", BarcodeEnabledSymbologiesKey} {
		if !shoptemplate.IsSeedable(k) {
			t.Errorf("%s is verified defaultable", k)
		}
	}
	for _, k := range []string{"printer.auto_print", "printer.address", "printer.drawer_pin", "notices.enabled", "reports.eod_time", "display.ui_scale", "sync.receipts_to_replicas", "delivery.service_state", "registration.stopped", "lan.access", "receipt.header1", "receipt.footer", "store.currency_display", "store.locale", "locations.address_enabled", "update.auto_enabled", "pos.zero_total_completes", "kiosk.payment_mode", "store.staff_locales", "payments.tips_enabled", "receipt.show_tax", "receipt.show_vat", "payments.default_method", "store.name", "auth.idle_lock_minutes", "unknown.future_key"} {
		if shoptemplate.IsSeedable(k) {
			t.Errorf("%s must not be defaultable yet", k)
		}
	}
	// Value checks come from the registry's type.
	for _, c := range []struct {
		key, val string
		ok       bool
	}{
		{"pos.allow_negative_inventory", "false", true},
		{"pos.allow_negative_inventory", "true", true},
		{"pos.allow_negative_inventory", "1", false},
		{CatalogPrePackUnitPriceEnabledKey, "1", true}, // this switch is stored 1/0
		{CatalogPrePackUnitPriceEnabledKey, "0", true},
		{CatalogPrePackUnitPriceEnabledKey, "true", false},
		{"kiosk.idle_reset_seconds", "0", true},
		{"kiosk.idle_reset_seconds", "600", true},
		{"kiosk.idle_reset_seconds", "601", false},
		{"sale.browsing_mode", "strip_overflow", true},
		{"sale.browsing_mode", "bogus", false},
		{"sale.display_no_scheme", "lifetime_no_reset", true},
		{"reports.business_day_start", "04:30", true},
		{"reports.business_day_start", "24:00", false},
		{"receipt.logo_align", "left", true},
		{"receipt.show_barcode", "false", true},
		{"registers.auto_retire_days", "6", false},
		{"registers.auto_retire_days", "30", true},
		{"backup.retention_days", "366", false},
		{"delivery.unmapped_policy", "placeholder", true},
		{"printer.receipt_policy", "ask", true},
		{"printer.receipt_policy", "sometimes", false},
		{"barcode_enabled_symbologies", "[]", false},
		{"barcode_enabled_symbologies", "[\"NOPE\"]", false},
		{"barcode_enabled_symbologies", "[\"EAN13\",\"EAN13\"]", false},
		{"barcode_enabled_symbologies", "[\"EAN13\",\"CODE128\"]", true},
		{"theme", "monarch", true},
	} {
		if got := shoptemplate.SeedValueValid(c.key, c.val); got != c.ok {
			t.Errorf("SeedValueValid(%s, %q) = %v, want %v", c.key, c.val, got, c.ok)
		}
	}
}

// Regression: a cloud default of false was silently dropped (the old hand-kept
// whitelist accepted only "true"). Now it is stored, and unknown keys stay a
// quiet no-op.
func TestReplaceCloudShopTypeDefaults_AcceptsFalseAndIgnoresUnknownKeysQuietly(t *testing.T) {
	r, _ := historyRepo(t)
	ctx := context.Background()
	if err := r.Set(ctx, ShopTypeKey, "service"); err != nil {
		t.Fatal(err)
	}
	n, err := r.ReplaceCloudShopTypeDefaults(ctx, []ShopTypeDefault{
		{ShopType: "service", Key: "pos.allow_negative_inventory", Value: "false", Version: 2},
		{ShopType: "service", Key: "kiosk.idle_reset_seconds", Value: "90", Version: 1},
		{ShopType: "service", Key: CatalogPrePackUnitPriceEnabledKey, Value: "1", Version: 1},
		{ShopType: "service", Key: "some.future_key", Value: "x", Version: 1}, // a newer admin's key: ignored, no error
		{ShopType: "service", Key: "kiosk.idle_reset_seconds", Value: "9999", Version: 1},
	})
	if err != nil || n != 3 {
		t.Fatalf("kept %d, err %v; want 3 valid rows and no error", n, err)
	}
	if v, ok, _ := r.EffectiveValue(ctx, "pos.allow_negative_inventory"); !ok || v != "false" {
		t.Fatalf("a cloud default of false must apply, got %q %v", v, ok)
	}
	if v, ok, _ := r.EffectiveValue(ctx, "kiosk.idle_reset_seconds"); !ok || v != "90" {
		t.Fatalf("int default = %q %v", v, ok)
	}
}

// The template is ONE fixed key set: every shop type has every key, each value
// validates against the registry rule, and the type-specific seeds stay inside.
func TestShopTypeMatrix_EveryTypeHasEveryKeyAndValuesValidate(t *testing.T) {
	m, err := ShopTypeMatrix()
	if err != nil {
		t.Fatal(err)
	}
	for _, typ := range []string{"cafe", "hospitality", "retail", "service", "market_stall", "other"} {
		col, ok := m[typ]
		if !ok {
			t.Fatalf("shop type %s missing from the matrix", typ)
		}
		for _, k := range TemplateKeys() {
			v, ok := col[k]
			if !ok || v == "" {
				t.Errorf("%s lacks a value for %s", typ, k)
				continue
			}
			if !shoptemplate.SeedValueValid(k, v) {
				t.Errorf("%s: %s = %q does not validate against the registry", typ, k, v)
			}
		}
		if len(col) != len(TemplateKeys()) {
			t.Errorf("%s has %d keys, the template has %d", typ, len(col), len(TemplateKeys()))
		}
	}
	if m["retail"]["catalog_pre_pack_unit_price_enabled"] != "1" || m["cafe"]["catalog_pre_pack_unit_price_enabled"] != "0" ||
		m["service"]["sale.order_type_prompt"] != "off" || m["cafe"]["sale.order_type_prompt"] != "top" {
		t.Error("the type-specific seeds must stay inside the matrix")
	}
}
