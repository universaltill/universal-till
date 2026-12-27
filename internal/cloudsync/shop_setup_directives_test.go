package cloudsync

import (
	"context"
	"errors"
	"testing"
)

// The shop setup directives (tax codes, receipt logo, tables, registers, test
// print): the names are registered once, here, so each feature only fills in
// its own handler.

var shopSetupWant = []string{
	"save_tax_code", "set_items_tax_code", "set_option_tax_codes",
	"set_receipt_logo",
	"save_table", "set_table_enabled", "set_floor_plan",
	"save_register", "retire_register", "activate_register",
	"test_print",
	"set_payment_settings",
	"set_sell_screen", "generate_missing_skus", "start_update",
}

func TestShopSetupTypesAreRegistered(t *testing.T) {
	if len(shopSetupTypes) != len(shopSetupWant) {
		t.Fatalf("registered %d types, want %d", len(shopSetupTypes), len(shopSetupWant))
	}
	for _, typ := range shopSetupWant {
		if !shopSetupTypes[typ] {
			t.Errorf("%s is not registered", typ)
		}
		// Shop-wide, primary-wins synced data: the main till applies it. A
		// test print is for one till's own printer.
		if got, want := mainTillOnlyTypes[typ], typ != TypeTestPrint && typ != TypeStartUpdate; got != want {
			t.Errorf("%s main till only = %v, want %v", typ, got, want)
		}
		if got, want := deviceTargetedTypes[typ], typ == TypeTestPrint || typ == TypeStartUpdate; got != want {
			t.Errorf("%s device targeted = %v, want %v", typ, got, want)
		}
	}
}

func TestShopSetupWithoutAHandlerIsNotSupported(t *testing.T) {
	for _, typ := range shopSetupWant {
		status, msg := apply(context.Background(), directive{Type: typ, Payload: map[string]any{}}, Hooks{})
		// The cloud reads exactly this wording as "this till is too old".
		if status != "failed" || msg != typ+" is not supported on this till" {
			t.Errorf("%s: status=%q msg=%q", typ, status, msg)
		}
	}
}

func TestShopSetupReachesItsOwnHandler(t *testing.T) {
	for _, typ := range shopSetupWant {
		var got ShopSetupPayload
		hooks := Hooks{ShopSetup: map[string]ShopSetupHook{typ: func(_ context.Context, p ShopSetupPayload) (string, error) {
			got = p
			return "", nil
		}}}
		status, msg := apply(context.Background(), directive{ID: "d1", Type: typ, Payload: map[string]any{"id": "x"}}, hooks)
		if status != "applied" || msg != "done" {
			t.Errorf("%s: status=%q msg=%q", typ, status, msg)
		}
		if got["id"] != "x" {
			t.Errorf("%s: payload = %v", typ, got)
		}
		hooks.ShopSetup[typ] = func(context.Context, ShopSetupPayload) (string, error) { return "", errors.New("no such row") }
		if status, msg := apply(context.Background(), directive{Type: typ}, hooks); status != "failed" || msg != "no such row" {
			t.Errorf("%s refusal: status=%q msg=%q", typ, status, msg)
		}
	}
}

func TestShopSetupReportKeysAreGated(t *testing.T) {
	for _, k := range []string{"tax_codes", "floor_plan", "receipt_logo", "payment_settings", "vouchers", "low_stock"} {
		if !gatedReportKey[k] {
			t.Errorf("%s would force a full check-in every tick: not in GatedReportKeys", k)
		}
	}
}
