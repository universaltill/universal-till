package httpx

import "testing"

// A warning said "amount 1200 EUR" for 12.00: read as money it is a hundred
// times too much (ut-docs#8997).
func TestFormatMoneyCode(t *testing.T) {
	defer InitCurrency(ActiveCurrency().Code)
	for _, active := range []string{"EUR", "BHD"} {
		InitCurrency(active)
		for _, c := range []struct {
			minor      int64
			code, want string
		}{
			{1200, "EUR", "EUR 12.00"}, {5, "eur", "EUR 0.05"}, {120000, "GBP", "GBP 1,200.00"},
			{1200, "JPY", "JPY 1,200"}, {12500, "BHD", "BHD 12.500"}, {500, "BHD", "BHD 0.500"},
			{12500, "KWD", "KWD 12.500"}, {1200, "CLP", "CLP 1,200"}, {-1200, "EUR", "-EUR 12.00"},
		} {
			if got := FormatMoneyCode(c.minor, c.code); got != c.want {
				t.Errorf("till in %s: %d %s = %q, want %q", active, c.minor, c.code, got, c.want)
			}
		}
	}
	InitCurrency("JPY")
	if got := FormatMoneyCode(1200, ""); got != "JPY 1,200" {
		t.Errorf("own currency = %q", got)
	}

	// A till that sold in BHD before the three decimals were known keeps two:
	// its stored 1250 is 12.50.
	defer InitCurrencyDecimalsInForce("", 0)
	InitCurrency("BHD")
	InitCurrencyDecimalsInForce("BHD", 2)
	for _, code := range []string{"BHD", ""} {
		if got := FormatMoneyCode(1250, code); got != "BHD 12.50" {
			t.Errorf("till with two decimals, code %q = %q, want BHD 12.50", code, got)
		}
	}
	if got := FormatMoneyCode(12500, "KWD"); got != "KWD 12.500" {
		t.Errorf("another currency on that till = %q", got)
	}
}
