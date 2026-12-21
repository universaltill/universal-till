package cloudsync

import (
	"context"
	"errors"
	"testing"
)

// Kitchen stations from my. (ADR-0255 Proposed, class 3b): the dispatch
// validates the payload shape; the hook (pages.cloudSaveKitchenStation & co.)
// does the till-side work.

func TestApplyKitchenStationDirectives_NilHooks(t *testing.T) {
	for _, typ := range []string{"save_kitchen_station", "set_kitchen_station_enabled"} {
		status, msg := apply(context.Background(), directive{Type: typ, Payload: map[string]any{
			"name": "Grill", "destination_type": "display", "station_id": "s1", "enabled": false,
		}}, Hooks{})
		if status != "failed" || msg != typ+" is not supported on this till" {
			t.Fatalf("%s nil hook: status=%q msg=%q", typ, status, msg)
		}
	}
}

func TestApplySaveKitchenStation(t *testing.T) {
	var gotID, gotName, gotDest string
	hooks := Hooks{SaveKitchenStation: func(_ context.Context, id, name, dest string) (string, error) {
		gotID, gotName, gotDest = id, name, dest
		return "ok", nil
	}}
	if status, msg := apply(context.Background(), directive{Type: "save_kitchen_station", Payload: map[string]any{"destination_type": "display"}}, hooks); status != "failed" || msg != "missing name" {
		t.Fatalf("no name: %q %q", status, msg)
	}
	if status, msg := apply(context.Background(), directive{Type: "save_kitchen_station", Payload: map[string]any{"name": "Grill"}}, hooks); status != "failed" || msg != "missing destination_type" {
		t.Fatalf("no destination: %q %q", status, msg)
	}
	// Create (no id) and edit (id) both reach the hook, trimmed.
	status, _ := apply(context.Background(), directive{Type: "save_kitchen_station", Payload: map[string]any{"name": " Grill ", "destination_type": " both "}}, hooks)
	if status != "applied" || gotID != "" || gotName != "Grill" || gotDest != "both" {
		t.Fatalf("create: %q id=%q name=%q dest=%q", status, gotID, gotName, gotDest)
	}
	status, _ = apply(context.Background(), directive{Type: "save_kitchen_station", Payload: map[string]any{"id": " s1 ", "name": "Grill", "destination_type": "printer"}}, hooks)
	if status != "applied" || gotID != "s1" {
		t.Fatalf("edit: %q id=%q", status, gotID)
	}
	// The hook's refusal is the failure message, verbatim.
	hooks.SaveKitchenStation = func(context.Context, string, string, string) (string, error) {
		return "", errors.New("Choose this station's printer on the till first, then turn it on")
	}
	status, msg := apply(context.Background(), directive{Type: "save_kitchen_station", Payload: map[string]any{"id": "s1", "name": "G", "destination_type": "printer"}}, hooks)
	if status != "failed" || msg != "Choose this station's printer on the till first, then turn it on" {
		t.Fatalf("refusal: %q %q", status, msg)
	}
}

func TestApplySetKitchenStationEnabled(t *testing.T) {
	var gotID string
	var got *bool
	hooks := Hooks{SetKitchenStationEnabled: func(_ context.Context, id string, enabled bool) (string, error) {
		gotID, got = id, &enabled
		return "ok", nil
	}}
	if status, msg := apply(context.Background(), directive{Type: "set_kitchen_station_enabled", Payload: map[string]any{"enabled": true}}, hooks); status != "failed" || msg != "missing station_id" {
		t.Fatalf("no id: %q %q", status, msg)
	}
	// enabled must be present and a boolean: absent is never read as "disable".
	for _, p := range []map[string]any{{"station_id": "s1"}, {"station_id": "s1", "enabled": "maybe"}} {
		if status, msg := apply(context.Background(), directive{Type: "set_kitchen_station_enabled", Payload: p}, hooks); status != "failed" || msg != "missing or invalid enabled" {
			t.Fatalf("payload %v: %q %q", p, status, msg)
		}
	}
	if got != nil {
		t.Fatal("hook ran on a bad payload")
	}
	for _, tc := range []struct {
		raw  any
		want bool
	}{{false, false}, {true, true}, {"false", false}, {"true", true}} {
		got = nil
		status, _ := apply(context.Background(), directive{Type: "set_kitchen_station_enabled", Payload: map[string]any{"station_id": "s1", "enabled": tc.raw}}, hooks)
		if status != "applied" || gotID != "s1" || got == nil || *got != tc.want {
			t.Fatalf("enabled=%v: %q id=%q got=%v", tc.raw, status, gotID, got)
		}
	}
}

// Main-till only (kitchen_stations is primary-wins synced), and applying one
// re-sends the device report, which carries the kitchen_stations list.
func TestKitchenStationDirectivesAreMainTillOnlyAndReReport(t *testing.T) {
	for _, typ := range []string{"save_kitchen_station", "set_kitchen_station_enabled"} {
		if !mainTillOnlyTypes[typ] {
			t.Errorf("%s missing from mainTillOnlyTypes", typ)
		}
		if !deviceReportTypes[typ] {
			t.Errorf("%s missing from deviceReportTypes", typ)
		}
	}
}
