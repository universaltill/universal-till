package httpx

import (
	"regexp"
	"testing"
)

var threeDecimalCodes = []string{"BHD", "JOD", "KWD", "LYD", "OMR", "TND"}

// The six ISO currencies with three decimals are offered: 1 dinar is 1000
// minor units, and every amount is written and read with three decimals.
func TestThreeDecimalCurrencies_AreOfferedWithThreeDecimals(t *testing.T) {
	defer SnapshotStateForTests()()
	iso := map[string]string{}
	for _, e := range loadISOListOne(t).Entries {
		iso[e.Code] = e.Minor
	}
	for _, code := range threeDecimalCodes {
		if iso[code] != "3" {
			t.Fatalf("ISO list: %s has %q decimals, want 3", code, iso[code])
		}
		if !IsKnownCurrency(code) {
			t.Errorf("IsKnownCurrency(%s) = false", code)
		}
		c := CurrencyByCode(code)
		if c.Decimals != 3 || c.Display != code || c.Suffix {
			t.Errorf("%s = %+v, want 3 decimals written with its code", code, c)
		}
		// A build from before the data file wrote the code with 2 decimals.
		if n, differs := LegacyCurrencyDecimals(code); !differs || n != 2 {
			t.Errorf("LegacyCurrencyDecimals(%s) = %d, %v; want 2, true", code, n, differs)
		}
	}
	// No ISO currency with three decimals is left out.
	for code, minor := range iso {
		if minor == "3" && !IsKnownCurrency(code) {
			t.Errorf("ISO currency %s has three decimals and is not offered", code)
		}
	}

	InitCurrency("KWD")
	InitCurrencyDisplay(CurrencyDisplayAuto)
	InitCurrencyDecimalsInForce("KWD", 3)
	for minor, want := range map[int64]string{
		12345:   "KWD 12.345",
		1500:    "KWD 1.500",
		5:       "KWD 0.005",
		1234567: "KWD 1,234.567",
		-250:    "-KWD 0.250",
		0:       "KWD 0.000",
	} {
		if got := FormatMoney(minor, "en-GB"); got != want {
			t.Errorf("FormatMoney(%d) = %q, want %q", minor, got, want)
		}
	}
	if got := FormatMoneyPrint(12345, "en-GB", "cp858"); got != "KWD 12.345" {
		t.Errorf("printed = %q, want %q", got, "KWD 12.345")
	}
	if got := FormatMoneyIn(12345, "KWD", "en-GB"); got != "KWD 12.345" {
		t.Errorf("FormatMoneyIn = %q, want %q", got, "KWD 12.345")
	}

	// Typed amounts: up to three decimals; a fourth is refused, never rounded.
	for raw, want := range map[string]int64{"12.345": 12345, "1.5": 1500, "1.50": 1500, "2": 2000, "0.005": 5, "0.05": 50} {
		got, err := ParseMoneyMajor(raw, 3)
		if err != nil || got != want {
			t.Errorf("ParseMoneyMajor(%q, 3) = %d, %v; want %d", raw, got, err, want)
		}
	}
	if got, err := ParseMoneyMajor("1.2345", 3); err == nil {
		t.Errorf("ParseMoneyMajor(1.2345, 3) = %d, want a refusal", got)
	}
	re := regexp.MustCompile("^(?:" + MoneyPattern(3) + ")$")
	for _, ok := range []string{"12.345", "1.5", "2", "0.005"} {
		if !re.MatchString(ok) {
			t.Errorf("the input pattern %q refuses %q", MoneyPattern(3), ok)
		}
	}
	if re.MatchString("1.2345") {
		t.Errorf("the input pattern %q accepts four decimals", MoneyPattern(3))
	}
}

// A till that sold under KWD on an earlier build (2 decimals) keeps them.
func TestThreeDecimalCurrencies_LegacyTillKeepsTwoDecimals(t *testing.T) {
	defer SnapshotStateForTests()()
	InitCurrency("KWD")
	InitCurrencyDisplay(CurrencyDisplayAuto)
	InitCurrencyDecimalsInForce("KWD", 2)
	if got := FormatMoney(1250, "en-GB"); got != "KWD 12.50" {
		t.Errorf("legacy KWD till: %q, want %q", got, "KWD 12.50")
	}
}

// "1,250" on a three-decimal till may mean 1.250 or 1250: it is refused, as
// a two-decimal till refuses it, in the server parser and in the field
// pattern. A comma with one or two digits is still a decimal comma.
func TestThreeDecimalCurrencies_CommaWithThreeDigitsIsRefused(t *testing.T) {
	for _, bad := range []string{"1,250", "0,005", "12,345"} {
		if got, err := ParseMoneyMajor(bad, 3); err == nil {
			t.Errorf("ParseMoneyMajor(%q, 3) = %d, want a refusal (thousands or decimals?)", bad, got)
		}
		if got, err := ParseMoneyMajor(bad, 2); err == nil {
			t.Errorf("ParseMoneyMajor(%q, 2) = %d, want a refusal", bad, got)
		}
	}
	for raw, want := range map[string]int64{"1,25": 1250, "1,5": 1500, "1.250": 1250, "0.005": 5} {
		if got, err := ParseMoneyMajor(raw, 3); err != nil || got != want {
			t.Errorf("ParseMoneyMajor(%q, 3) = %d, %v; want %d", raw, got, err, want)
		}
	}
	re := regexp.MustCompile("^(?:" + MoneyPatternLocalIn(3, "") + ")$")
	for _, ok := range []string{"1.250", "1,25", "1,5", "2", "0.005"} {
		if !re.MatchString(ok) {
			t.Errorf("the local input pattern %q refuses %q", MoneyPatternLocalIn(3, ""), ok)
		}
	}
	for _, bad := range []string{"1,250", "0,005", "1.2345", "1,2345"} {
		if re.MatchString(bad) {
			t.Errorf("the local input pattern %q accepts %q", MoneyPatternLocalIn(3, ""), bad)
		}
	}
	if got := MoneyPatternLocalIn(2, ""); got != `[0-9٠-٩۰-۹]+([.,٫][0-9٠-٩۰-۹]{1,2})?` {
		t.Errorf("MoneyPatternLocalIn(2) changed: %q", got)
	}
}
