package plugins

import (
	"strings"
	"testing"
)

// A relay refund ref must name something: "/params/" with no name, or a
// nested "/params/a/b", is refused when the manifest loads (ut-docs#8587 nit).
func TestParseManifest_RelayRefundRef(t *testing.T) {
	for ref, ok := range map[string]bool{
		"/params/charge_id": true,
		"/payment_id":       true,
		"/a/b":              true,
		"/params/":          false,
		"/params/a/b":       false,
		"":                  false,
		"params/x":          false,
		"/bad-char":         false,
	} {
		raw := `{"id":"com.example.relay","name":"R","version":"1.0.0","runtime":"wasm","entrypoint":"p.wasm",
"entries":[{"type":"payment","key":"relay_x","label":"R","trigger_event":"payment.relay_x.requested",
"config":{"connect":{"custody":"relay","relay_refund":{"op":"refund","ref":"` + ref + `"}}}}]}`
		_, err := ParseManifest(strings.NewReader(raw))
		if (err == nil) != ok {
			t.Errorf("ref %q: err = %v, want ok %v", ref, err, ok)
		}
	}
}
