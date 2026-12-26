package pluginview

import (
	"strings"
	"testing"
)

// A number field's stepper (step, min, max, presets) and a time grid's
// resizable blocks (resize_action), ADR-0121 s7 addendum 2026-12-17 part C.
// Both are generic: a whole-number field with -/+ buttons and quick values,
// and a block whose length the operator drags in slot steps.

func numberForm(extra string) string {
	return `{"type":"form","action":"save","submit":{"literal":"Save"},"fields":[{"name":"len","label":{"literal":"Length"},"kind":"number","value":"45"` + extra + `}]}`
}

func TestDecode_NumberStepper(t *testing.T) {
	ok := `,"step":5,"min":5,"max":480,"presets":[15,30,45,60,90,120]`
	d, err := DecodeViewAnswer([]byte(doc(numberForm(ok))), testCtx)
	if err != nil {
		t.Fatalf("valid stepper refused: %v", err)
	}
	f := prepareField(d.Components[0].Form.Fields[0], func(x Text) string { return *x.Literal }, "")
	if f.Step != 5 || f.Min == nil || *f.Min != 5 || f.Max == nil || *f.Max != 480 || len(f.Presets) != 6 || f.Presets[2] != 45 {
		t.Fatalf("prepared stepper = %+v", f)
	}
	if !f.Stepper() {
		t.Fatal("a field with a step is not drawn as a stepper")
	}
	n := "N"
	plain := prepareField(Field{Name: "n", Label: Text{Literal: &n}, Kind: "number"}, func(x Text) string { return *x.Literal }, "")
	if plain.Stepper() {
		t.Fatal("a plain number field is drawn as a stepper")
	}
	cases := []struct{ name, raw, want string }{
		{"step on a text field", `{"type":"form","action":"s","submit":{"literal":"S"},"fields":[{"name":"t","label":{"literal":"T"},"kind":"text","step":5}]}`, "number field"},
		{"negative step", numberForm(`,"step":-5`), "step"},
		{"step too big", numberForm(`,"step":100001`), "step"},
		{"min over max", numberForm(`,"step":5,"min":60,"max":30`), "min"},
		{"preset under min", numberForm(`,"step":5,"min":10,"presets":[5]`), "preset"},
		{"preset over max", numberForm(`,"step":5,"max":100,"presets":[120]`), "preset"},
		{"too many presets", numberForm(`,"presets":[1,2,3,4,5,6,7,8,9]`), "presets"},
		{"preset twice", numberForm(`,"presets":[15,15]`), "twice"},
		{"value not whole", strings.Replace(numberForm(`,"step":5`), `"45"`, `"4.5"`, 1), "whole"},
	}
	for _, tc := range cases {
		_, err := DecodeViewAnswer([]byte(doc(tc.raw)), testCtx)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", tc.name, err, tc.want)
		}
	}
}

const tgResize = `{"type":"time_grid","label":{"literal":"C"},"minutes":600,"step_min":15,"columns":[{"label":{"literal":"A"}}],
 "blocks":[{"col":0,"from":60,"to":150,"title":{"literal":"Tom"},"tone":1,"key":"b1","resizable":true,"light_spans":[{"from":90,"to":120}]},
           {"col":0,"from":300,"to":330,"title":{"literal":"Ravi"},"tone":2,"key":"b2"}],
 "block_action":{"action":"open","label":{"literal":"Open"}},
 "resize_action":{"action":"size","label":{"literal":"Change length"}},
 "slots":[{"col":0,"at":90,"key":"t1","label":{"literal":"Book 08:30"}},{"col":0,"at":105,"key":"t2","label":{"literal":"Book 08:45"}},{"col":0,"at":135,"key":"t3","label":{"literal":"Book 09:15"}}],
 "slot_action":{"action":"pick","label":{"literal":"Book"}}}`

func TestDecode_TimeGridResize(t *testing.T) {
	d, err := DecodeViewAnswer([]byte(doc(tgResize)), testCtx)
	if err != nil {
		t.Fatalf("valid resizable grid refused: %v", err)
	}
	g := prepareTimeGrid(d.Components[0].TimeGrid, func(x Text) string { return *x.Literal }, false)
	if g.ResizeAction == nil || g.ResizeAction.Action != "size" || g.ResizeAction.Label != "Change length" {
		t.Fatalf("resize action = %+v", g.ResizeAction)
	}
	bs := g.Columns[0].Blocks
	if !bs[0].Resizable || bs[1].Resizable {
		t.Fatalf("resizable flags = %v %v, want true false", bs[0].Resizable, bs[1].Resizable)
	}
	// A free slot inside a block's light span (a processing gap: the
	// person is free) is drawn above the block; one over the block's solid
	// part or outside it is not (t3 at 135 lies in the block's own 120..150).
	over := map[string]bool{}
	for _, s := range g.Columns[0].Slots {
		over[s.Key] = s.Over
	}
	if !over["t1"] || !over["t2"] || over["t3"] {
		t.Fatalf("slots over a light span = %v, want t1 t2 only", over)
	}
	grid := func(blocks string, act bool) string {
		a := `,"block_action":{"action":"open","label":{"literal":"Open"}}`
		if act {
			a += `,"resize_action":{"action":"size","label":{"literal":"Size"}}`
		}
		return `{"type":"time_grid","label":{"literal":"C"},"minutes":600,"step_min":15,"columns":[{"label":{"literal":"A"}}],"blocks":[` + blocks + `]` + a + `}`
	}
	cases := []struct{ name, raw, want string }{
		{"resizable with no resize_action", grid(`{"col":0,"from":0,"to":30,"title":{"literal":"x"},"tone":1,"key":"k","resizable":true}`, false), "resize_action"},
		{"resizable with no key", grid(`{"col":0,"from":0,"to":30,"title":{"literal":"x"},"tone":1,"resizable":true}`, true), "key"},
		{"bad resize action", strings.Replace(grid(`{"col":0,"from":0,"to":30,"title":{"literal":"x"},"tone":1,"key":"k","resizable":true}`, true), `"action":"size"`, `"action":"Size!"`, 1), "action"},
	}
	for _, tc := range cases {
		_, err := DecodeViewAnswer([]byte(doc(tc.raw)), testCtx)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", tc.name, err, tc.want)
		}
	}
}

// Pick anywhere (part C): select_action is posted when free slots are
// dragged over; it needs the slot_action (a tap still books one slot).
func TestDecode_TimeGridSelect(t *testing.T) {
	grid := func(extra string) string {
		return `{"type":"time_grid","label":{"literal":"C"},"minutes":600,"step_min":15,"columns":[{"label":{"literal":"A"}}],` +
			`"slots":[{"col":0,"at":0,"key":"t1","label":{"literal":"Book"}}]` + extra + `}`
	}
	ok := grid(`,"slot_action":{"action":"pick","label":{"literal":"Book"}},"select_action":{"action":"sel","label":{"literal":"Drag"}}`)
	d, err := DecodeViewAnswer([]byte(doc(ok)), testCtx)
	if err != nil {
		t.Fatalf("valid select grid refused: %v", err)
	}
	g := prepareTimeGrid(d.Components[0].TimeGrid, func(x Text) string { return *x.Literal }, false)
	if g.SelectAction == nil || g.SelectAction.Action != "sel" || g.SelectAction.Label != "Drag" {
		t.Fatalf("select action = %+v", g.SelectAction)
	}
	for name, raw := range map[string]string{
		"no slot_action": `{"type":"time_grid","label":{"literal":"C"},"minutes":600,"step_min":15,"columns":[{"label":{"literal":"A"}}],"select_action":{"action":"sel","label":{"literal":"Drag"}}}`,
		"bad action":     strings.Replace(ok, `"action":"sel"`, `"action":"Sel!"`, 1),
	} {
		if _, err := DecodeViewAnswer([]byte(doc(raw)), testCtx); err == nil || !strings.Contains(err.Error(), "select_action") && !strings.Contains(err.Error(), "action") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
