package numtext

import "testing"

func TestLatin(t *testing.T) {
	for _, c := range []struct {
		in      string
		decimal byte
		want    string
	}{
		{"", '.', ""},
		{"45.00", ',', "45.00"},
		{"٠١٢٣٤٥٦٧٨٩", '.', "0123456789"},
		{"۰۱۲۳۴۵۶۷۸۹", '.', "0123456789"},
		{"٤۵0", '.', "450"},
		{"٤٥٫٠٠", '.', "45.00"},
		{"١٫٢٥٠", ',', "1,250"},
		{"-٤٥", '.', "-45"},
		// Not decimal marks and never dropped: the reader's grammar refuses them.
		{"١٬٢٣٤", '.', "1٬234"},
		{"٤٥،٠٠", '.', "45،00"},
		// Other scripts' digits are not this rule's.
		{"४५ ４５", '.', "४५ ４５"},
	} {
		if got := Latin(c.in, c.decimal); got != c.want {
			t.Errorf("Latin(%q, %q) = %q, want %q", c.in, c.decimal, got, c.want)
		}
	}
}

func TestParseQuantity(t *testing.T) {
	for in, want := range map[string]float64{
		"3": 3, " ٣ ": 3, "٠": 0, "۰": 0, "١٫٥": 1.5, "٤٥": 45, "-٤٥": -45, "٤٫٥": 4.5, "4.5": 4.5,
	} {
		got, err := ParseQuantity(in)
		if err != nil || got != want {
			t.Errorf("ParseQuantity(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", " ", "٫", "،", "٣٬٠", "١٬٠٠٠", "٤٥،٠", "١٫٢٫٣", "1,5", "NaN", "Inf", "-inf", "1e999", "abc",
		// strconv.ParseFloat reads these; a typed quantity is never one of them.
		"1_0", "١_٠", "0x10", "0x1p4", "0X1P4", "infinity", "+Inf", "nan"} {
		if got, err := ParseQuantity(in); err == nil {
			t.Errorf("ParseQuantity(%q) = %v, want an error", in, got)
		}
	}
}

// A float the till itself wrote into a hidden field ({{ .Qty }} prints a
// large one as "1e+06") still reads back.
func TestParseQuantity_ReadsWhatTheTillWrites(t *testing.T) {
	for in, want := range map[string]float64{"1e+06": 1e6, "1e-07": 1e-7, "0.125": 0.125, "+3": 3} {
		if got, err := ParseQuantity(in); err != nil || got != want {
			t.Errorf("ParseQuantity(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
}
