package plugins

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// ut-docs#7769: a raw "plugins.type.channel" key reached the Plugin Store
// because the taxonomy grew faster than the locale file. Every taxonomy
// entry needs a label, so a 24th type fails here, not on a shop's screen.
func TestEveryCanonicalTypeHasALabel(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "web", "locales", "en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var en map[string]string
	if err := json.Unmarshal(raw, &en); err != nil {
		t.Fatal(err)
	}
	if len(CanonicalTypes) != 23 {
		t.Logf("taxonomy has %d types", len(CanonicalTypes))
	}
	for _, ty := range CanonicalTypes {
		if en["plugins.type."+ty] == "" {
			t.Errorf("web/locales/en.json has no plugins.type.%s", ty)
		}
	}
}
