package pos

import "testing"

// ut-docs#7593 (SALE-2): a fully-discounted inclusive sale stores tax 0 and
// total 0, which the old rule read as exclusive.
func TestInferTaxInclusive_LegacyFullyDiscountedReadsInclusive(t *testing.T) {
	cases := []struct {
		name                string
		sub, disc, tax, tot int64
		want                bool
	}{
		{"fully discounted", 1200, 1200, 0, 0, true},
		{"over discounted", 1200, 5000, 0, 0, true},
		{"all zero stays exclusive", 0, 0, 0, 0, false},
		{"zero tax no discount", 1200, 0, 0, 1200, false},
		{"partly discounted zero tax", 1200, 200, 0, 1000, false},
	}
	for _, tc := range cases {
		if got := InferTaxInclusive(tc.sub, tc.disc, tc.tax, tc.tot, 0, 0); got != tc.want {
			t.Errorf("%s: InferTaxInclusive(%d,%d,%d,%d) = %v, want %v", tc.name, tc.sub, tc.disc, tc.tax, tc.tot, got, tc.want)
		}
	}
}

func TestSaleTaxInclusive_StoredWins(t *testing.T) {
	yes, no := true, false
	// Stored false beats an inclusive-looking header.
	if SaleTaxInclusive(&no, 1200, 1200, 0, 0, 0, 0) {
		t.Error("stored false must win over the legacy inference")
	}
	// Stored true beats an exclusive-looking header.
	if !SaleTaxInclusive(&yes, 0, 0, 0, 0, 0, 0) {
		t.Error("stored true must win over the legacy inference")
	}
	// nil falls back to the inference.
	if !SaleTaxInclusive(nil, 1200, 1200, 0, 0, 0, 0) {
		t.Error("nil must infer inclusive for a fully discounted header")
	}
	if SaleTaxInclusive(nil, 1000, 0, 200, 1200, 0, 0) {
		t.Error("nil must infer exclusive when tax is added on top")
	}
}
