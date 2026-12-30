package entitlement

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// ut-docs#8963: which parts of a till's set-up the cloud asks for. Anything
// but a list of names, or a cloud that stops sending it, asks for nothing.
func TestSetupReportsAskedFor(t *testing.T) {
	for raw, want := range map[string]string{
		`["printer_setup","item_stations"]`: "item_stations,printer_setup",
		`["printer_setup","a,b","",7]`:      "",
		`["printer_setup","A,b"]`:           "printer_setup",
		`[]`:                                "", `null`: "", ``: "", `"printer_setup"`: "",
	} {
		b := Block{Plan: "shop", SubscriptionStatus: StatusActive, SetupReports: json.RawMessage(raw)}
		got, err := b.Values(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if v, ok := got[KeySetupReports]; !ok || v != want {
			t.Errorf("%q: %q (written %v), want %q", raw, v, ok, want)
		}
	}
	r := mapReader{KeySetupReports: "item_stations,printer_setup"}
	if !AsksSetupReport(context.Background(), r, "printer_setup") || AsksSetupReport(context.Background(), r, "printer") ||
		AsksSetupReport(context.Background(), mapReader{}, "printer_setup") {
		t.Error("only a listed report is asked for")
	}
}
