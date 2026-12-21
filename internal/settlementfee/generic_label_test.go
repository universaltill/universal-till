package settlementfee

import "testing"

// Owner ruling 2026-12-16: core names no provider. A fee line whose own
// label key the till has (a plugin's locale bundle may supply
// "reports.eod.<name>") shows that label; one it does not have falls back to
// core's generic GenericLocaleKey ("payment fees"), so a provider needs no
// core string to have its fee shown. Without the generic key either, nothing.
func TestParse_UnknownLabelFallsBackToGenericKey(t *testing.T) {
	body := []byte(`{"currency":"GBP","provider_fee_lines":[` +
		`{"provider":"acme","label_key":"day_close.acme_fee","fee_minor":5},` +
		`{"provider":"demo","label_key":"day_close.demo_fee","fee_minor":7}]}`)
	hasGeneric := func(k string) bool { return k == GenericLocaleKey || k == "reports.eod.demo_fee" }
	got, err := Parse(body, hasGeneric)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v err %v", got, err)
	}
	if got[0].LocaleKey != GenericLocaleKey || got[0].Provider != "acme" || got[0].Fee.Minor() != 5 {
		t.Errorf("unknown label: %+v, want the generic key", got[0])
	}
	if got[1].LocaleKey != "reports.eod.demo_fee" {
		t.Errorf("plugin-supplied label: %+v, want its own key", got[1])
	}
	if got, _ := Parse(body, func(string) bool { return false }); len(got) != 0 {
		t.Errorf("no keys at all: got %+v, want none", got)
	}
}
