package data

import "testing"

// Owner ruling 2026-12-16: core names no provider. A payment plugin's legacy
// core credential-source key (payments.<provider id>.credential_source) is
// shop-wide through the generic "payments." family, for any provider id,
// with no provider-named entry in the list.
func TestSettingScope_ProviderCredentialSourceIsShopWideForAnyProvider(t *testing.T) {
	for _, id := range []string{"demo", "acme_pay", "x1"} {
		if got := SettingScope("payments." + id + ".credential_source"); got != SettingShopWide {
			t.Errorf("payments.%s.credential_source = %v, want shop-wide", id, got)
		}
	}
}
