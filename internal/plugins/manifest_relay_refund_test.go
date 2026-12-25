package plugins

import (
	"os"
	"path/filepath"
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
		"/params":           false,
		"":                  false,
		"params/x":          false,
		"/bad-char":         false,
	} {
		raw := relayRefundManifest(ref)
		_, err := ParseManifest(strings.NewReader(raw))
		if (err == nil) != ok {
			t.Errorf("ref %q: err = %v, want ok %v", ref, err, ok)
		}
	}
}

func relayRefundManifest(ref string) string {
	return `{"id":"com.example.relay","name":"R","version":"1.0.0","runtime":"wasm","entrypoint":"p.wasm","canonical_type":"payment","device_arch":"any",
"entries":[{"type":"payment","key":"relay_x","label":"R","trigger_event":"payment.relay_x.requested",
"config":{"connect":{"custody":"relay","relay_refund":{"op":"refund","ref":"` + ref + `"}}}}]}`
}

// The marketplace path (VerifyManifest) refuses the same refs as ParseManifest.
func TestVerifyManifest_RelayRefundRef(t *testing.T) {
	mv := structuralOnlyVerifier()
	p := filepath.Join(t.TempDir(), "manifest.json")
	for ref, ok := range map[string]bool{"/params/charge_id": true, "/params/": false, "/params": false} {
		if err := os.WriteFile(p, []byte(relayRefundManifest(ref)), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := mv.VerifyManifest(p)
		if (err == nil) != ok {
			t.Errorf("VerifyManifest ref %q: err = %v, want ok %v", ref, err, ok)
		}
	}
}
