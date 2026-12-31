package pluginview

import "testing"

// ut-docs#9013: a plugin screen's number field is read in own digits and the
// plugin receives 0-9.
func TestDecodeForm_OwnDigitNumbers(t *testing.T) {
	for in, want := range map[string]string{"٤٥": "45", "-۴۵": "-45", "٤٫٥": "4.5", " ٤,٥ ": "4.5"} {
		s, err := DecodeForm(map[string][]string{"_action": {"save"}, "_kind.n": {"number"}, "n": {in}}, 2, "GBP", "ar")
		if err != nil || len(s.Invalid) != 0 || s.Values["n"] != want {
			t.Errorf("number %q: %+v, %v; want %q", in, s, err, want)
		}
	}
	for _, in := range []string{"١٬٢٣٤", "٤٥،٠", "٫", "٤٫", "١٫٢٫٣"} {
		s, err := DecodeForm(map[string][]string{"_action": {"save"}, "_kind.n": {"number"}, "n": {in}}, 2, "GBP", "ar")
		if err != nil || len(s.Invalid) != 1 {
			t.Errorf("number %q: %+v, %v; want it invalid", in, s, err)
		}
	}
}
