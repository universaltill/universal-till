package pluginview

import (
	"strings"
	"testing"
)

// ut-docs#7468: form field kind "date" (a plain YYYY-MM-DD string).

func dateForm(value string) string {
	v := ""
	if value != "" {
		v = `,"value":` + value
	}
	return `{"type":"form","action":"save","submit":{"literal":"Save"},"fields":[{"name":"d","label":{"literal":"Day"},"kind":"date"` + v + `}]}`
}

func TestDecodeViewAnswer_DateField_7468(t *testing.T) {
	for _, ok := range []string{``, `"2031-12-31"`, `"2028-02-29"`} {
		if _, err := DecodeViewAnswer([]byte(doc(dateForm(ok))), testCtx); err != nil {
			t.Errorf("value %s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{`"2026-02-30"`, `"31/12/2026"`, `"20261231"`, `"2026-1-5"`, `""`, `20261231`, `true`, `"2031-12-31 "`} {
		_, err := DecodeViewAnswer([]byte(doc(dateForm(bad))), testCtx)
		if err == nil {
			t.Errorf("value %s accepted", bad)
			continue
		}
		if !strings.Contains(err.Error(), "date") {
			t.Errorf("value %s: err %q does not name the date", bad, err)
		}
	}
	// The kind list in the error names date.
	_, err := DecodeViewAnswer([]byte(doc(`{"type":"form","action":"s","submit":{"literal":"S"},"fields":[{"name":"d","label":{"literal":"D"},"kind":"time"}]}`)), testCtx)
	if err == nil || !strings.Contains(err.Error(), "file or date") {
		t.Fatalf("unknown kind error = %v, want it to list date", err)
	}
}

func TestDecodeForm_DateKind_7468(t *testing.T) {
	post := func(v string) Submission {
		s, err := DecodeForm(map[string][]string{"_action": {"save"}, "_kind.d": {"date"}, "d": {v}}, 2, "GBP", "")
		if err != nil {
			t.Fatalf("DecodeForm(%q): %v", v, err)
		}
		return s
	}
	if s := post("2031-12-31"); s.Values["d"] != "2031-12-31" || len(s.Invalid) != 0 {
		t.Fatalf("valid date: values=%v invalid=%v", s.Values, s.Invalid)
	}
	for _, bad := range []string{"2026-13-01", "2026-02-30", "31/12/2026", "2031-12-31x", "x"} {
		s := post(bad)
		if _, in := s.Values["d"]; in || len(s.Invalid) != 1 || s.Invalid[0] != "d" {
			t.Errorf("%q: values=%v invalid=%v, want left out and listed invalid", bad, s.Values, s.Invalid)
		}
	}
	if s := post(""); len(s.Values) != 0 || len(s.Invalid) != 0 {
		t.Fatalf("empty date: values=%v invalid=%v, want absent and not invalid", s.Values, s.Invalid)
	}
}

func TestPrepare_DateFieldRefillsLikeText_7468(t *testing.T) {
	d, err := DecodeViewAnswer([]byte(doc(dateForm(`"2031-12-31"`))), testCtx)
	if err != nil {
		t.Fatal(err)
	}
	v := d.Prepare("en")
	v.Refill("save", map[string][]string{"d": {"2032-01-02"}})
	if got := v.Components[0].Fields[0].Value; got != "2032-01-02" {
		t.Fatalf("refilled date = %q", got)
	}
}
