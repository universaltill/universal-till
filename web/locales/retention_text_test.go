package locales

import (
	"encoding/json"
	"strings"
	"testing"
)

// ut-docs#8918: the report retention setting chooses a place (this till, the
// cloud, or both). The help said it also chooses "for how long"; nothing on
// the card does.
func TestReportRetentionHelpNamesOnlyThePlace(t *testing.T) {
	raw, err := FS.ReadFile("en.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	help := m["settings.retention.help"]
	if help == "" || strings.Contains(help, "how long") {
		t.Fatalf("settings.retention.help = %q promises a length the card cannot set", help)
	}
}
