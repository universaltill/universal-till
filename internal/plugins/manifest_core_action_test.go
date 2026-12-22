package plugins

import (
	"strings"
	"testing"
)

// Owner 2026-12-22: a button entry's target_action may name a core action
// ("core:<name>"); the till runs its own gated action for it. Only known core
// actions, only on a button, and never together with opens_view.
func TestParseManifest_ButtonCoreAction(t *testing.T) {
	good := `,"entries":[{"type":"button","key":"no-sale","label":"No Sale","target_action":"core:no_sale"}]`
	if _, err := ParseManifest(strings.NewReader(manifestWith(good))); err != nil {
		t.Fatalf("core:no_sale refused: %v", err)
	}
	plainEvent := `,"entries":[{"type":"button","key":"b","label":"B","target_action":"my.event"}]`
	if _, err := ParseManifest(strings.NewReader(manifestWith(plainEvent))); err != nil {
		t.Fatalf("a plain event target_action must stay allowed: %v", err)
	}
	for name, entries := range map[string]string{
		"unknown core action": `,"entries":[{"type":"button","key":"b","label":"B","target_action":"core:refund_all"}]`,
		"on a page entry":     `,"entries":[{"type":"page","key":"p","label":"P","route":"/plugin/t/p","target_action":"core:no_sale"}]`,
		"with opens_view": `,"entries":[{"type":"button","key":"b","label":"B","target_action":"core:no_sale","opens_view":"t.log"},` +
			`{"type":"page","key":"log","label":"Log","route":"/plugin/t/log","view":"t.log"}]`,
	} {
		_, err := ParseManifest(strings.NewReader(manifestWith(entries)))
		if err == nil || !strings.Contains(err.Error(), "core action") {
			t.Errorf("%s: want a core action refusal, got %v", name, err)
		}
	}
}
