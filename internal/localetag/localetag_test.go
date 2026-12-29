package localetag

import "testing"

func TestNormalizeMemoIsBounded(t *testing.T) {
	for n := 0; n < 1000; n++ {
		Normalize("Xx-" + string(rune('A'+n%26)) + string(rune('A'+n/26%26)) + string(rune('A'+n/676)))
	}
	if m := localeMemo.Load(); m != nil && len(*m) > localeMemoMax {
		t.Fatalf("memo grew to %d", len(*m))
	}
	if got := Normalize("ZZ_Ab"); got != "zz-ab" {
		t.Fatalf("Normalize after the memo is full = %q", got)
	}
}
