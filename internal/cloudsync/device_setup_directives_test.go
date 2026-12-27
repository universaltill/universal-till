package cloudsync

import (
	"context"
	"testing"
)

// Printer set-up and item routing from my. (ut-docs#8963): the printer types
// name one till, the routing type is the main till's.
func TestDeviceSetupTypesAreRegistered(t *testing.T) {
	for typ, target := range map[string]bool{
		"set_printer": true, "find_printers": true, "set_station_printer": true, "set_item_stations": false,
		"find_card_readers": true, "add_card_reader": true, "change_card_reader": true, "remove_card_reader": true,
		"set_shop_currency": false, "set_report_storage": false,
	} {
		if !shopSetupTypes[typ] {
			t.Errorf("%s is not registered", typ)
		}
		if deviceTargetedTypes[typ] != target {
			t.Errorf("%s device targeted = %v, want %v", typ, deviceTargetedTypes[typ], target)
		}
		if mainTillOnlyTypes[typ] == target {
			t.Errorf("%s main till only = %v, want %v", typ, mainTillOnlyTypes[typ], !target)
		}
		status, msg := apply(context.Background(), directive{Type: typ, Payload: map[string]any{}}, Hooks{})
		if status != "failed" || msg != typ+" is not supported on this till" {
			t.Errorf("%s without a handler: %q %q", typ, status, msg)
		}
	}
	for _, k := range []string{"printer_setup", "item_stations", "card_reader_setup", "shop_basics"} {
		if !gatedReportKey[k] {
			t.Errorf("%s is not in GatedReportKeys", k)
		}
	}
}
