package addresslookup

import "testing"

func lines(rows []Address) []string {
	var out []string
	for _, a := range rows {
		out = append(out, a.Number+" "+a.Street)
	}
	return out
}

func TestTidyRows_NumericOrderFlatsAndNoDuplicatesNoCap(t *testing.T) {
	in := []Address{
		{Street: "Station Road", Number: "10", Postcode: "N3 2SG"},
		{Street: "Station Road", Number: "2", Postcode: "N3 2SG"},
		{Street: "Station Road", Number: "Flat 10, 122A", Postcode: "N3 2SG"},
		{Street: "Station Road", Number: "Flat 3, 122A", Postcode: "N3 2SG"},
		{Street: "Station Road", Number: "122A", Postcode: "N3 2SG"},
		{Street: "Station Road", Number: "122", Postcode: "N3 2SG"},
		{Street: "Station Road", Number: "2", Postcode: "N3 2SG"}, // duplicate
		{Street: "Albert Road", Number: "9", Postcode: "N3 2SG"},
	}
	want := []string{"9 Albert Road", "2 Station Road", "10 Station Road", "122 Station Road", "122A Station Road", "Flat 3, 122A Station Road", "Flat 10, 122A Station Road"}
	got := lines(TidyRows(in))
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("row %d = %q, want %q (all: %v)", i, got[i], want[i], got)
		}
	}
	var big []Address
	for i := 1; i <= 3000; i++ {
		big = append(big, Address{Street: "Long Road", Number: itoa(i)})
	}
	if n := len(TidyRows(big)); n != 3000 {
		t.Fatalf("normalize capped the list at %d", n)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	s := ""
	for i > 0 {
		s = string(rune('0'+i%10)) + s
		i /= 10
	}
	return s
}

func TestStreetOnly(t *testing.T) {
	if !StreetOnly([]Address{{Street: "A"}, {Street: "B"}}) || !StreetOnly(nil) {
		t.Error("streets without buildings are street-only")
	}
	if StreetOnly([]Address{{Street: "A"}, {Street: "B", Number: "4"}}) {
		t.Error("one building makes it not street-only")
	}
}
