package plugins

import (
	"fmt"
	"strings"
	"testing"
)

func actionManifest(perms, hooks, actions string) string {
	return fmt.Sprintf(`{"id":"com.example.pay","name":"Pay","version":"1.0.0","runtime":"none","canonical_type":"integration","device_arch":"any","permissions":[%s],"hooks":[%s],"actions":%s}`, perms, hooks, actions)
}

const (
	actPerm  = `"events:receive"`
	actHook  = `{"event":"ui.settings.action.ask","action":"settings"}`
	pairDecl = `[{"id":"pair_reader","label":"pay.pair","input":[{"key":"pairing_code","type":"text","label":"pay.code","required":true,"max_len":12}],"messages":["pay.paired"],"owner_only":true}]`
)

func TestManifestActions(t *testing.T) {
	m, err := ParseManifest(strings.NewReader(actionManifest(actPerm, actHook, pairDecl)))
	if err != nil {
		t.Fatal(err)
	}
	a := m.Action("pair_reader")
	if a == nil || !a.OwnerOnly || a.Messages[0] != "pay.paired" || a.Input[0].MaxLen != 12 {
		t.Fatalf("action = %+v", a)
	}
	one := func(s string) string { return "[" + s + "]" }
	five := strings.TrimSuffix(strings.Repeat(`{"id":"a","label":"l"},`, 5), ",")
	for name, raw := range map[string]string{
		"no hook":            actionManifest(actPerm, "", pairDecl),
		"no permission":      actionManifest("", actHook, pairDecl),
		"too many":           actionManifest(actPerm, actHook, one(five)),
		"duplicate id":       actionManifest(actPerm, actHook, `[{"id":"a","label":"l"},{"id":"a","label":"l"}]`),
		"host id space":      actionManifest(actPerm, actHook, one(`{"id":"test:x","label":"l"}`)),
		"no label":           actionManifest(actPerm, actHook, one(`{"id":"a"}`)),
		"free text message":  actionManifest(actPerm, actHook, one(`{"id":"a","label":"l","messages":["It worked!"]}`)),
		"secret input":       actionManifest(actPerm, actHook, one(`{"id":"a","label":"l","input":[{"key":"api_key","type":"text","label":"l"}]}`)),
		"secret typed input": actionManifest(actPerm, actHook, one(`{"id":"a","label":"l","input":[{"key":"k","type":"secret","label":"l"}]}`)),
		"choice no options":  actionManifest(actPerm, actHook, one(`{"id":"a","label":"l","input":[{"key":"k","type":"choice","label":"l"}]}`)),
	} {
		if _, err := ParseManifest(strings.NewReader(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestActionValidInput(t *testing.T) {
	a := &ManifestAction{Input: []ManifestActionInput{
		{Key: "code", Type: "text", Required: true, MaxLen: 4}, {Key: "n", Type: "number"}, {Key: "b", Type: "bool"},
		{Key: "c", Type: "choice", Options: []ManifestSettingOption{{Value: "x"}}},
	}}
	for _, ok := range []map[string]string{{"code": "7K3Q"}, {"code": "a", "n": "-3", "b": "true", "c": "x"}} {
		if !a.ValidInput(ok) {
			t.Errorf("%v refused", ok)
		}
	}
	for _, bad := range []map[string]string{nil, {"code": ""}, {"code": "toolong"}, {"code": "a\n"}, {"code": "a", "extra": "1"},
		{"code": "a", "n": "1.5"}, {"code": "a", "b": "yes"}, {"code": "a", "c": "y"}} {
		if a.ValidInput(bad) {
			t.Errorf("%v accepted", bad)
		}
	}
}
