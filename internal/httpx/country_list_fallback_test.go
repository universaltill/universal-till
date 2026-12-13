package httpx

import "testing"

// Owner 2026-12-13: the customer address forms showed a plain "GB" box because
// the base reference pack had not arrived. The country list then falls back to
// the built-in list, named in the viewer's language, so the searchable country
// dropdown always works (free text for the rest stays possible).
func TestCountryList_FallsBackToBuiltInWhenNoPack(t *testing.T) {
	list := FuncsFor("en")["countryList"].(func() []map[string]string)()
	if len(list) < 200 {
		t.Fatalf("country list has %d entries, want the full built-in list", len(list))
	}
	var gb string
	for _, c := range list {
		if c["Code"] == "GB" {
			gb = c["Name"]
		}
	}
	if gb == "" || gb == "GB" {
		t.Fatalf("GB is named %q, want its English name", gb)
	}
}
