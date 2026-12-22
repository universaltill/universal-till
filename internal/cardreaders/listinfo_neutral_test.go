package cardreaders

import (
	"encoding/json"
	"testing"
)

// Owner ruling 2026-12-16: core names no provider. A plugin's own
// "<provider>_error" list code (its provider's API failed) is shown as the
// generic provider_error label, for any provider id; core lists no vendor's
// code.
func TestParseListAnswer_ProviderOwnErrorIsGeneric(t *testing.T) {
	for _, code := range []string{"acme_error", "demo2_error", "provider_error"} {
		if g := ParseListAnswer(json.RawMessage(`{"readers":[],"error":"` + code + `"}`)); g.Error != "provider_error" {
			t.Errorf("%s: got %q, want provider_error", code, g.Error)
		}
	}
	for _, code := range []string{"_error", "Bad_error", "a b_error", "x_error_y"} {
		if g := ParseListAnswer(json.RawMessage(`{"readers":[],"error":"` + code + `"}`)); g.Error != "unknown" {
			t.Errorf("%q: got %q, want unknown", code, g.Error)
		}
	}
}

// A reader id is the generic "<prefix>_<id>" shape a provider's reader API
// uses; a typed serial (no prefix) is not one. No provider prefix is named.
func TestIsReaderID_GenericShape(t *testing.T) {
	for id, want := range map[string]bool{"rdr_ABC123": true, "trm_1": true, "TESTS710": false, "_x": false, "abc_": false, "a b_1": false, "ab_c d": false} {
		if IsReaderID(id) != want {
			t.Errorf("%q: want %v", id, want)
		}
	}
}
