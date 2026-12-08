package httpx

import (
	"strings"
	"testing"
)

// ut-docs#7769: a plugin type with no locale key must never render the raw
// key ("plugins.type.channel") on the Plugin Store.
func TestPluginTypeLabel_NeverRendersRawKey(t *testing.T) {
	for _, in := range []string{"zzz_unknown", "channel", "background_job", "", "x"} {
		got := PluginTypeLabel("en", in)
		if strings.Contains(got, "plugins.") {
			t.Errorf("PluginTypeLabel(%q) = %q leaks a raw key", in, got)
		}
	}
	// An unknown type reads "Other": never the raw key, never the raw id.
	if got := PluginTypeLabel("en", "zzz_unknown"); got != "Other" {
		t.Errorf("unknown type = %q, want %q", got, "Other")
	}
	if got := PluginTypeLabel("en", ""); got != "" {
		t.Errorf("empty type = %q, want empty", got)
	}
}
