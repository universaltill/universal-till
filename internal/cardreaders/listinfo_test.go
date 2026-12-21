package cardreaders

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseListAnswer_DropsUnknownFields_CapsLabel_IgnoresNonTmr(t *testing.T) {
	long := strings.Repeat("L", 100)
	raw := `{"readers":[
	 {"reader_id":"tmr_ok1","label":"` + long + `","device_type":"stripe_s700","status":"online","location":"tml_1","livemode":false,"serial_number":"SECRET","ip_address":"10.0.0.9"},
	 {"id":"tmr_ok2","label":"B","status":"offline","livemode":true},
	 {"reader_id":"TESTS710","label":"typed","status":"online"},
	 {"reader_id":"","label":"empty"},
	 {"reader_id":"tmr_<script>","label":"bad chars"}]}`
	got := ParseListAnswer(json.RawMessage(raw))
	if len(got.Readers) != 2 {
		t.Fatalf("want 2 rows (non tmr_ ignored), got %+v", got.Readers)
	}
	a := got.Readers[0]
	if a.ID != "tmr_ok1" || len([]rune(a.Label)) != MaxLabelRunes || a.DeviceType != "stripe_s700" || !a.Online() || a.Location != "tml_1" {
		t.Errorf("row 0 wrong: %+v", a)
	}
	if a.LiveMode == nil || *a.LiveMode {
		t.Errorf("livemode false must be kept as false: %+v", a.LiveMode)
	}
	b := got.Readers[1]
	if b.ID != "tmr_ok2" || b.Online() || b.LiveMode == nil || !*b.LiveMode {
		t.Errorf("row 1 wrong: %+v", b)
	}
	// Known fields only: the struct has no place for serial or ip.
	if s := string(mustJSON(t, got)); strings.Contains(s, "SECRET") || strings.Contains(s, "10.0.0.9") {
		t.Errorf("unknown fields leaked: %s", s)
	}
}

func TestParseListAnswer_BoundedAndFailSafe(t *testing.T) {
	var rows []string
	for i := 0; i < 40; i++ {
		rows = append(rows, `{"reader_id":"tmr_`+strings.Repeat("a", 3)+string(rune('a'+i%26))+string(rune('a'+i/26))+`","status":"online"}`)
	}
	got := ParseListAnswer(json.RawMessage(`{"readers":[` + strings.Join(rows, ",") + `]}`))
	if len(got.Readers) != MaxListRows {
		t.Errorf("rows must be capped at %d, got %d", MaxListRows, len(got.Readers))
	}
	for name, raw := range map[string]string{"empty": "", "malformed": `{"readers":[`, "oversize": `{"readers":[],"x":"` + strings.Repeat("x", MaxAnswerBytes) + `"}`} {
		if g := ParseListAnswer(json.RawMessage(raw)); len(g.Readers) != 0 || g.Error != "" {
			t.Errorf("%s: want empty answer, got %+v", name, g)
		}
	}
}

func TestParseListAnswer_ErrorCodeOnlyKnown(t *testing.T) {
	g := ParseListAnswer(json.RawMessage(`{"readers":[],"error":"reader_mode_mismatch"}`))
	if g.Error != "reader_mode_mismatch" {
		t.Errorf("got %q", g.Error)
	}
	g = ParseListAnswer(json.RawMessage(`{"readers":[],"error":"<script>alert(1)</script>"}`))
	if g.Error != "unknown" {
		t.Errorf("an unknown error code must be mapped to unknown, got %q", g.Error)
	}
}

func TestIsReaderID(t *testing.T) {
	for id, want := range map[string]bool{"tmr_abc123": true, "TESTS710": false, "tmr_": false, "": false, "tmr_a b": false} {
		if IsReaderID(id) != want {
			t.Errorf("%q: want %v", id, want)
		}
	}
}

func mustJSON(t *testing.T, v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
