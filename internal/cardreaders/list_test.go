package cardreaders

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// ut-docs#8204 slice 1: the `.readers` op:"list" answer parser.

func TestParseListAnswer_OnlyKnownFields(t *testing.T) {
	raw := `{"extra":{"a":1},"readers":[
	 {"reader_id":"tmr_A","label":"Counter","state":"ready","secret":"sk_live_x","device_sw":"x","nested":{"k":[1,2]}},
	 {"reader_id":"tmr_B","label":"Bar","state":"busy","other":null}]}`
	got := parseList(json.RawMessage(raw))
	want := []Listed{{Ref: "tmr_A", Label: "Counter", State: Ready}, {Ref: "tmr_B", Label: "Bar", State: Busy}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func listOne(label string) []Listed {
	b, _ := json.Marshal(map[string]any{"readers": []any{map[string]any{"reader_id": "tmr_A", "label": label, "state": "ready"}}})
	return parseList(b)
}

func TestParseListAnswer_LabelCap(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"41 multibyte", strings.Repeat("é", 41), strings.Repeat("é", 40)},
		{"41 ascii", strings.Repeat("a", 41), strings.Repeat("a", 40)},
		{"controls and bidi", "  A\x01\x7f\u202eB  ", "AB"},
		{"only controls", "\x01\x02\u202e", ""},
		{"only invisible format and separators", "\u200b\ufeff\u2028\u2029\u2060", ""},
		{"invisible inside kept text", "Fr\u200bont\u2028 Desk", "Front Desk"},
		{"cut leaves space", strings.Repeat("a", 39) + " b", strings.Repeat("a", 39)},
	}
	for _, c := range cases {
		got := listOne(c.in)
		if len(got) != 1 {
			t.Fatalf("%s: rows = %d", c.name, len(got))
		}
		if got[0].Label != c.want || !utf8.ValidString(got[0].Label) {
			t.Errorf("%s: label = %q, want %q", c.name, got[0].Label, c.want)
		}
	}
}

func TestParseListAnswer_InvalidIDsDropped(t *testing.T) {
	raw := `{"readers":[
	 {"reader_id":""},{"reader_id":"../x"},{"reader_id":".a"},{"reader_id":"a b"},
	 {"reader_id":"` + strings.Repeat("a", 129) + `"},{"reader_id":123},{"reader_id":null},{"reader_id":{}},
	 {"reader_id":"tmr_A","state":"ready"},{"reader_id":"TESTS710","state":"ready"}]}`
	got := parseList(json.RawMessage(raw))
	if len(got) != 2 || got[0].Ref != "tmr_A" || got[1].Ref != "TESTS710" {
		t.Fatalf("got %+v (core keeps any valid id; the plugin filters by provider format)", got)
	}
}

func TestParseListAnswer_Bounded(t *testing.T) {
	pad := `{"readers":[{"reader_id":"A","label":"` + strings.Repeat("x", MaxAnswerBytes) + `"}]}`
	for name, in := range map[string]string{
		"oversize": pad, "brace": "{", "null": "null", "obj": `{"readers":{}}`,
		"str": `{"readers":"x"}`, "empty": "", "array": "[]",
	} {
		if got := parseList(json.RawMessage(in)); len(got) != 0 {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}

func TestParseListAnswer_RowCap(t *testing.T) {
	var rows []string
	for i := 0; i < 20; i++ {
		rows = append(rows, fmt.Sprintf(`{"reader_id":"r%d","state":"ready"}`, i))
		rows = append(rows, `{"reader_id":"../bad"}`)
	}
	got := parseList(json.RawMessage(`{"readers":[` + strings.Join(rows, ",") + `]}`))
	if len(got) != MaxRefsPerCall || got[0].Ref != "r0" || got[15].Ref != "r15" {
		t.Fatalf("got %d rows: %+v", len(got), got)
	}
}

func TestParseListAnswer_Dedupe(t *testing.T) {
	got := parseList(json.RawMessage(`{"readers":[
	 {"reader_id":"A","label":"First","state":"ready"},{"reader_id":"A","label":"Second","state":"offline"}]}`))
	if len(got) != 1 || got[0].Label != "First" || got[0].State != Ready {
		t.Fatalf("got %+v", got)
	}
}

func TestParseListAnswer_States(t *testing.T) {
	cases := map[string]State{
		`"ready"`: Ready, `"busy"`: Busy, `"offline"`: Offline, `"needs_setup"`: NeedsSetup, `"unknown"`: Unknown,
		`"unchecked"`: Unknown, `"READY"`: Unknown, `1`: Unknown, `null`: Unknown,
	}
	for in, want := range cases {
		got := parseList(json.RawMessage(`{"readers":[{"reader_id":"A","state":` + in + `}]}`))
		if len(got) != 1 || got[0].State != want {
			t.Errorf("state %s: got %+v, want %s", in, got, want)
		}
	}
	got := parseList(json.RawMessage(`{"readers":[{"reader_id":"A"}]}`))
	if len(got) != 1 || got[0].State != Unknown {
		t.Errorf("missing state: %+v", got)
	}
	// a non-string label keeps the row with an empty label
	got = parseList(json.RawMessage(`{"readers":[{"reader_id":"A","label":5}]}`))
	if len(got) != 1 || got[0].Label != "" {
		t.Errorf("numeric label: %+v", got)
	}
}

func manyRows(n int, ready ...int) string {
	st := map[int]bool{}
	for _, i := range ready {
		st[i] = true
	}
	var rows []string
	for i := 1; i <= n; i++ {
		state := "offline"
		if st[i] {
			state = "ready"
		}
		rows = append(rows, fmt.Sprintf(`{"reader_id":"tmr_%d","label":"R%d","state":%q}`, i, i, state))
	}
	return `{"readers":[` + strings.Join(rows, ",") + `]}`
}

func TestParseListAnswerTrunc(t *testing.T) {
	if _, tr := ParseListAnswerTrunc(json.RawMessage(manyRows(MaxRefsPerCall))); tr {
		t.Fatal("exactly the cap is not truncated")
	}
	rows, tr := ParseListAnswerTrunc(json.RawMessage(manyRows(MaxRefsPerCall + 1)))
	if !tr || len(rows) != MaxRefsPerCall {
		t.Fatalf("truncated=%v len=%d", tr, len(rows))
	}
	// invalid and duplicate rows beyond the cap do not count as valid rows
	extra := strings.TrimSuffix(manyRows(MaxRefsPerCall), "]}") + `,{"reader_id":"bad id"},{"reader_id":"tmr_1"}]}`
	if _, tr := ParseListAnswerTrunc(json.RawMessage(extra)); tr {
		t.Fatal("invalid/duplicate rows must not mark truncation")
	}
}

func TestParseListAnswer_ByteBoundary(t *testing.T) {
	base := `{"readers":[{"reader_id":"A","label":"`
	tail := `"}]}`
	pad := MaxAnswerBytes - len(base) - len(tail)
	ok := json.RawMessage(base + strings.Repeat("x", pad) + tail)
	if len(ok) != MaxAnswerBytes {
		t.Fatalf("setup len %d", len(ok))
	}
	if got := parseList(ok); len(got) != 1 {
		t.Fatalf("8192 bytes must parse, got %v", got)
	}
	over := json.RawMessage(base + strings.Repeat("x", pad+1) + tail)
	if got := parseList(over); got != nil {
		t.Fatalf("8193 bytes must be refused, got %v", got)
	}
}

// parseList is ParseListAnswerTrunc without the truncation flag.
func parseList(raw json.RawMessage) []Listed {
	out, _ := ParseListAnswerTrunc(raw)
	return out
}
