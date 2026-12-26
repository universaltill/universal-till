package entitlement

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// ut-docs#8365: the runtime switch of the allergen editor. Only the JSON
// boolean true turns it on; a cloud that stops sending it turns it off.
func TestCatalogAllergensSwitch(t *testing.T) {
	for raw, want := range map[string]string{`true`: "true", `false`: "false", `"true"`: "false", `null`: "false", ``: "false"} {
		b := Block{Plan: "shop", SubscriptionStatus: StatusActive, CatalogAllergens: json.RawMessage(raw)}
		got, err := b.Values(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if got[KeyCatalogAllergens] != want {
			t.Errorf("%q: %s = %q, want %q", raw, KeyCatalogAllergens, got[KeyCatalogAllergens], want)
		}
	}
	if CatalogAllergens(context.Background(), mapReader{}) || !CatalogAllergens(context.Background(), mapReader{KeyCatalogAllergens: "true"}) {
		t.Error("CatalogAllergens must be off by default and on for \"true\"")
	}
}
