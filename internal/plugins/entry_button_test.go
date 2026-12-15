package plugins

import (
	"strings"
	"testing"
)

// ut-docs#8075: entry config.button, the manifest-declared, core-neutral
// seam that lets one payment entry carry a per-surface label and a
// manager-set "Button name" setting.

func buttonManifest(entryType, button, settings string) string {
	return `{"id":"com.test.btn","name":"Btn","version":"1.0.0","runtime":"wasm","entrypoint":"plugin.wasm",
	"canonical_type":"payment","permissions":["net:payment_broker","device:tap_to_pay"],
	"settings":[` + settings + `],
	"entries":[{"type":"` + entryType + `","key":"ent","label":"entry.label","trigger_event":"payment.ent.requested","route":"/x","config":{"tap":true,"provider":"p","button":` + button + `}}]}`
}

const okSettings = `{"key":"tap_name","type":"text","scope":"global","max_len":24},{"key":"dev_name","type":"text","scope":"global","max_len":24}`

func TestButtonConfig_ParsesValidBlock(t *testing.T) {
	blk := `{"name_setting":"tap_name","reader":{"label":"dev.label","name_setting":"dev_name"},"ios":{"label":"ios.label","name_setting":""}}`
	m, err := ParseManifest(strings.NewReader(buttonManifest("payment", blk, okSettings)))
	if err != nil {
		t.Fatalf("valid block refused: %v", err)
	}
	if m.Entries[0].Key != "ent" {
		t.Fatal("entry lost")
	}
}

func TestButtonConfig_ForSurface(t *testing.T) {
	cfg, ok := ParseButtonConfig(`{"tap":true,"button":{"name_setting":"tap_name","reader":{"label":"dev.label","name_setting":"dev_name"},"ios":{"label":"ios.label","name_setting":""},"future":{"label":"x"}}}`)
	if !ok {
		t.Fatal("not parsed")
	}
	cases := []struct{ surface, label, setting string }{
		{ButtonSurfaceBase, "entry.label", "tap_name"},
		{ButtonSurfaceReader, "dev.label", "dev_name"},
		{ButtonSurfaceIOS, "ios.label", ""}, // "" = no rename on iOS
		{"unknown", "entry.label", "tap_name"},
	}
	for _, c := range cases {
		l, s := cfg.For(c.surface, "entry.label")
		if l != c.label || s != c.setting {
			t.Errorf("For(%q) = (%q,%q), want (%q,%q)", c.surface, l, s, c.label, c.setting)
		}
	}
}

func TestButtonConfig_VariantInheritance(t *testing.T) {
	cfg, ok := ParseButtonConfig(`{"button":{"name_setting":"tap_name","reader":{}}}`)
	if !ok {
		t.Fatal("not parsed")
	}
	l, s := cfg.For(ButtonSurfaceReader, "entry.label")
	if l != "entry.label" || s != "tap_name" {
		t.Errorf("empty variant must inherit: (%q,%q)", l, s)
	}
}

func TestButtonConfig_AbsentOrBad(t *testing.T) {
	for _, in := range []string{"", "{}", `{"tap":true}`, "not json", `{"button":"x"}`, `{"button":[]}`} {
		if _, ok := ParseButtonConfig(in); ok {
			t.Errorf("ParseButtonConfig(%q) ok, want false", in)
		}
	}
}

func TestButtonConfig_RefusedAtParse(t *testing.T) {
	cases := map[string]struct{ typ, blk, settings string }{
		"undeclared setting":  {"payment", `{"name_setting":"nope"}`, okSettings},
		"not text":            {"payment", `{"name_setting":"n"}`, `{"key":"n","type":"number","scope":"global","max_len":24}`},
		"register scope":      {"payment", `{"name_setting":"n"}`, `{"key":"n","type":"text","scope":"register","max_len":24}`},
		"no max_len":          {"payment", `{"name_setting":"n"}`, `{"key":"n","type":"text","scope":"global"}`},
		"max_len 25":          {"payment", `{"name_setting":"n"}`, `{"key":"n","type":"text","scope":"global","max_len":25}`},
		"non-payment entry":   {"page", `{"name_setting":"tap_name"}`, okSettings},
		"empty label":         {"payment", `{"reader":{"label":""}}`, okSettings},
		"control char label":  {"payment", `{"reader":{"label":"a\nb"}}`, okSettings},
		"long label":          {"payment", `{"ios":{"label":"` + strings.Repeat("a", 129) + `"}}`, okSettings},
		"label not string":    {"payment", `{"ios":{"label":5}}`, okSettings},
		"button not object":   {"payment", `"x"`, okSettings},
		"variant not object":  {"payment", `{"reader":"x"}`, okSettings},
		"variant bad setting": {"payment", `{"reader":{"name_setting":"nope"}}`, okSettings},
		"setting not string":  {"payment", `{"name_setting":5}`, okSettings},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseManifest(strings.NewReader(buttonManifest(c.typ, c.blk, c.settings))); err == nil {
				t.Fatal("manifest accepted")
			}
		})
	}
}

// Review (ut-docs#8075): the non-payment refusal must come from the button
// rule itself, not from validateTapFields (the shared fixture carries tap).
func TestButtonConfig_NonPaymentEntryRefusedWithoutTap(t *testing.T) {
	man := `{"id":"com.test.btn","name":"Btn","version":"1.0.0","runtime":"wasm","entrypoint":"plugin.wasm",
	"canonical_type":"payment","settings":[` + okSettings + `],
	"entries":[{"type":"page","key":"ent","label":"entry.label","route":"/x","config":{"button":{"name_setting":"tap_name"}}}]}`
	_, err := ParseManifest(strings.NewReader(man))
	if err == nil || !strings.Contains(err.Error(), "config.button is only allowed on a payment entry") {
		t.Fatalf("err = %v, want the config.button payment-only refusal", err)
	}
}

// Review (ut-docs#8075, ADR-0198 legal condition): a tap entry may not name
// a rename setting for the iPhone build.
func TestButtonConfig_TapEntryIOSRenameRefused(t *testing.T) {
	blk := `{"name_setting":"tap_name","ios":{"label":"ios.label","name_setting":"dev_name"}}`
	_, err := ParseManifest(strings.NewReader(buttonManifest("payment", blk, okSettings)))
	if err == nil || !strings.Contains(err.Error(), "ios") {
		t.Fatalf("err = %v, want the iOS rename refusal", err)
	}
}
