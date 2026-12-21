package pluginview

import (
	"strings"
	"testing"
)

// G3 approve:"manager" on button/form and G2 document refresh (ADR-0121 s7
// amendment, 2026-12-15).

func docWith(top, components string) string {
	return `{"document":{"version":1` + top + `,"components":[` + components + `]}}`
}

func TestApprove_ButtonAndFormCarryTheApprovalWords(t *testing.T) {
	raw := doc(`
	  {"type":"button","action":"start","label":{"literal":"Connect"},
	   "approve":"manager","approve_summary":{"literal":"Start connecting"},
	   "approve_context":[{"literal":"Cafe <Nord>"},{"literal":"ending 1234"}]},
	  {"type":"form","action":"confirm","submit":{"literal":"Go"},"fields":[],
	   "approve":"manager","approve_summary":{"key":"plugin.demo.hello"}},
	  {"type":"button","action":"plain","label":{"literal":"Plain"}}`)
	d, err := DecodeViewAnswer([]byte(raw), testCtx)
	if err != nil {
		t.Fatal(err)
	}
	v := d.Prepare("en")
	ap := v.Approvals()
	if len(ap) != 2 {
		t.Fatalf("approvals %+v", ap)
	}
	if a := ap["start"]; a.Summary != "Start connecting" || len(a.Context) != 2 || a.Context[0] != "Cafe <Nord>" || a.Context[1] != "ending 1234" {
		t.Errorf("start %+v", a)
	}
	if _, ok := ap["plain"]; ok {
		t.Error("a plain button needs no approval")
	}
	if v.Components[0].Approve == nil || v.Components[2].Approve != nil {
		t.Errorf("components carry the flag: %+v", v.Components)
	}
}

func TestApprove_Refusals(t *testing.T) {
	cases := []struct{ name, comp, want string }{
		{"unknown level", `{"type":"button","action":"a","label":{"literal":"x"},"approve":"admin","approve_summary":{"literal":"s"}}`, "approve"},
		{"no summary", `{"type":"button","action":"a","label":{"literal":"x"},"approve":"manager"}`, "approve_summary"},
		{"summary without approve", `{"type":"button","action":"a","label":{"literal":"x"},"approve_summary":{"literal":"s"}}`, "approve"},
		{"context without approve", `{"type":"button","action":"a","label":{"literal":"x"},"approve_context":[{"literal":"s"}]}`, "approve"},
		{"too many context lines", `{"type":"button","action":"a","label":{"literal":"x"},"approve":"manager","approve_summary":{"literal":"s"},"approve_context":[{"literal":"1"},{"literal":"2"},{"literal":"3"}]}`, "approve_context"},
		{"foreign key", `{"type":"button","action":"a","label":{"literal":"x"},"approve":"manager","approve_summary":{"key":"nav.home"}}`, "own locale"},
		{"same action approved and not", `{"type":"button","action":"a","label":{"literal":"x"},"approve":"manager","approve_summary":{"literal":"s"}},{"type":"button","action":"a","label":{"literal":"y"}}`, "approve"},
	}
	for _, c := range cases {
		_, err := DecodeViewAnswer([]byte(doc(c.comp)), testCtx)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err=%v, want it to mention %q", c.name, err, c.want)
		}
	}
}

func TestRefresh_BoundsAndCarry(t *testing.T) {
	d, err := DecodeViewAnswer([]byte(docWith(`,"refresh":{"every_s":3}`, `{"type":"text","text":{"literal":"x"}}`)), testCtx)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Prepare("en").RefreshS; got != 3 {
		t.Errorf("RefreshS = %d", got)
	}
	d, err = DecodeViewAnswer([]byte(docWith(`,"refresh":{"every_s":60}`, ``)), testCtx)
	if err != nil || d.Prepare("en").RefreshS != 60 {
		t.Errorf("60 s: %v", err)
	}
	for _, n := range []string{"0", "2", "61", "-3"} {
		_, err := DecodeViewAnswer([]byte(docWith(`,"refresh":{"every_s":`+n+`}`, ``)), testCtx)
		if err == nil || !strings.Contains(err.Error(), "refresh") {
			t.Errorf("every_s %s accepted: %v", n, err)
		}
	}
	if _, err := DecodeViewAnswer([]byte(docWith(`,"refresh":{"every_s":5,"x":1}`, ``)), testCtx); err == nil {
		t.Error("an unknown refresh field must refuse the document")
	}
	d, _ = DecodeViewAnswer([]byte(doc(`{"type":"text","text":{"literal":"x"}}`)), testCtx)
	if d.Prepare("en").RefreshS != 0 {
		t.Error("no refresh by default")
	}
}

func TestRefresh_NotInAJobOrSeamAnswerShapeButFineInAction(t *testing.T) {
	raw := `{"document":{"version":1,"refresh":{"every_s":5},"components":[]}}`
	if _, err := DecodeActionAnswer([]byte(raw), testCtx); err != nil {
		t.Errorf("an action answer may keep refreshing: %v", err)
	}
}

func TestView_Fingerprint_ChangesWithWhatIsDrawnOnly(t *testing.T) {
	a, _ := DecodeViewAnswer([]byte(doc(`{"type":"text","text":{"literal":"one"}}`)), testCtx)
	b, _ := DecodeViewAnswer([]byte(doc(`{"type":"text","text":{"literal":"one"}}`)), testCtx)
	c, _ := DecodeViewAnswer([]byte(doc(`{"type":"text","text":{"literal":"two"}}`)), testCtx)
	va, vb, vc := a.Prepare("en"), b.Prepare("en"), c.Prepare("en")
	if va.Fingerprint() != vb.Fingerprint() || va.Fingerprint() == vc.Fingerprint() {
		t.Errorf("fingerprints %s %s %s", va.Fingerprint(), vb.Fingerprint(), vc.Fingerprint())
	}
}
