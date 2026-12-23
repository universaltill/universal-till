package reportspec

import "testing"

// ADR-0280: every report that is not a built-in template needs a paid plan,
// whatever its own plans field says.
func TestPaidFloor(t *testing.T) {
	for in, want := range map[string]string{
		"all": "local_plus", "local": "local_plus", "": "local_plus",
		"local_plus": "local_plus", "shop": "shop", "pro": "pro", "chain": "chain",
	} {
		if got := PaidFloor(in); got != want {
			t.Errorf("PaidFloor(%q) = %q, want %q", in, got, want)
		}
	}
}
