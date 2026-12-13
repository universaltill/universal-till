package shoptemplate

import (
	"testing"

	"github.com/universaltill/universal-till/internal/shopoverrides"
)

func TestSeedWhitelistIsClosed(t *testing.T) {
	for _, k := range []string{"sale.order_type_prompt", "sale.display_no_scheme", "sale.browsing_mode", "pos.allow_negative_inventory", "theme"} {
		if !IsSeedable(k) {
			t.Errorf("IsSeedable(%q) = false, want true", k)
		}
	}
	for _, k := range []string{"", "sale.other", "shop.type", "anything"} {
		if IsSeedable(k) {
			t.Errorf("IsSeedable(%q) = true, want false (not on the closed list)", k)
		}
	}
}

func TestSeedDenyPrefixesRefuseMoneyFiscalTaxAuthKeys(t *testing.T) {
	for _, k := range []string{
		"payments.stripe.enabled", "payment.terminal", "fiscal.mode", "tax.rate", "vat.scheme",
		"auth.pin_length", "staff.pin", "security.lock", "cloud.token", "registration.stopped", "privacy.consent", "backup.passphrase",
	} {
		if !IsDeniedSeedKey(k) {
			t.Errorf("IsDeniedSeedKey(%q) = false, want true", k)
		}
		if IsSeedable(k) {
			t.Errorf("IsSeedable(%q) = true, want false", k)
		}
	}
	for _, k := range []string{"sale.order_type_prompt", "theme"} {
		if IsDeniedSeedKey(k) {
			t.Errorf("IsDeniedSeedKey(%q) = true, want false", k)
		}
	}
}

func TestSeedValueValidation(t *testing.T) {
	if !SeedValueValid("sale.order_type_prompt", "off") || SeedValueValid("sale.order_type_prompt", "sideways") {
		t.Error("order_type_prompt must accept off and reject sideways")
	}
	if !SeedValueValid("sale.browsing_mode", "strip_overflow") || SeedValueValid("sale.browsing_mode", "off") {
		t.Error("browsing_mode accepts strip_overflow, not off")
	}
	// A switch can be defaulted off as well as on (a cloud default of false used to be dropped).
	if !SeedValueValid("pos.allow_negative_inventory", "true") || !SeedValueValid("pos.allow_negative_inventory", "false") || SeedValueValid("pos.allow_negative_inventory", "on") || SeedValueValid("pos.allow_negative_inventory", "") {
		t.Error("a bool key seeds its registry spelling, true and false, nothing else")
	}
	if !SeedValueValid("kiosk.idle_reset_seconds", "0") || !SeedValueValid("kiosk.idle_reset_seconds", "600") || SeedValueValid("kiosk.idle_reset_seconds", "601") || SeedValueValid("kiosk.idle_reset_seconds", "-1") || SeedValueValid("kiosk.idle_reset_seconds", "060") || SeedValueValid("kiosk.idle_reset_seconds", "abc") {
		t.Error("an int key seeds a canonical integer within min..max")
	}
	if !SeedValueValid("theme", "classic") || SeedValueValid("theme", "") {
		t.Error("theme accepts any non-empty name, never empty")
	}
	if SeedValueValid("payments.x", "1") {
		t.Error("off-list key never valid")
	}
}

func TestIsPerTillSeedKeyIsOnlyTheme(t *testing.T) {
	if !IsPerTillSeedKey("theme") || IsPerTillSeedKey("sale.order_type_prompt") {
		t.Error("theme is the single per-till seed (ADR-0190 amendment 1)")
	}
}

// The override set (ADR-0254 decision 3) is the seed whitelist: a key a shop
// type may default is exactly a key a shop may override (theme is per till
// and outside the model).
func TestOverrideKeysEqualSeedWhitelist(t *testing.T) {
	for _, k := range shopoverrides.TemplateDefaultKeys() {
		if !IsSeedable(k) || IsPerTillSeedKey(k) {
			t.Errorf("%s may carry an override but is not a shop-wide seedable key", k)
		}
	}
	for _, k := range SeedKeys() {
		if IsPerTillSeedKey(k) {
			continue
		}
		if !shopoverrides.IsTemplateDefault(k) {
			t.Errorf("%s is seedable but cannot carry an override: add it to shopoverrides", k)
		}
	}
}
