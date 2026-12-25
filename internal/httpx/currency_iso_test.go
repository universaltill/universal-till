package httpx

import (
	"encoding/xml"
	"os"
	"strconv"
	"testing"
)

// isoListOne is the shape of ISO 4217 "List one: Current currency & funds"
// as SIX (the ISO 4217 maintenance agency) publishes it. The copy under
// testdata was downloaded on 2026-12-25 from
// https://www.six-group.com/dam/download/financial-information/data-center/iso-currrency/lists/list-one.xml
// and carries Pblshd="2026-09-17".
type isoListOne struct {
	Published string `xml:"Pblshd,attr"`
	Entries   []struct {
		Code  string `xml:"Ccy"`
		Minor string `xml:"CcyMnrUnts"`
	} `xml:"CcyTbl>CcyNtry"`
}

func loadISOListOne(t *testing.T) isoListOne {
	t.Helper()
	raw, err := os.ReadFile("testdata/iso4217-list-one.xml")
	if err != nil {
		t.Fatal(err)
	}
	var l isoListOne
	if err := xml.Unmarshal(raw, &l); err != nil {
		t.Fatal(err)
	}
	if len(l.Entries) < 250 {
		t.Fatalf("ISO list has %d entries, expected the full list", len(l.Entries))
	}
	return l
}

// The embedded data file holds every code of the published ISO 4217 list,
// with ISO's minor-unit exponent unless the entry says why it differs.
func TestCurrencyData_HoldsEveryActiveISOCode(t *testing.T) {
	for _, e := range loadISOListOne(t).Entries {
		if e.Code == "" { // a territory with no universal currency
			continue
		}
		rec, ok := currencyRecordByCode(e.Code)
		if !ok {
			t.Errorf("ISO 4217 code %s is missing from currencies.json", e.Code)
			continue
		}
		iso, err := strconv.Atoi(e.Minor)
		if err != nil { // "N.A."
			if rec.NotOffered == "" {
				t.Errorf("%s has no minor unit in ISO 4217 and must not be offered", e.Code)
			}
			continue
		}
		switch {
		case rec.ISODecimals != nil:
			if *rec.ISODecimals != iso {
				t.Errorf("%s: iso_decimals %d, ISO 4217 says %d", e.Code, *rec.ISODecimals, iso)
			}
		case rec.Decimals != iso:
			t.Errorf("%s: decimals %d, ISO 4217 says %d (set iso_decimals and a note for a deliberate difference)", e.Code, rec.Decimals, iso)
		}
	}
}

// The picker offers every ISO currency with 0 or 2 decimals; the curated
// thirteen stay first, in their old order.
func TestCurrencies_OfferEveryZeroAndTwoDecimalISOCurrency(t *testing.T) {
	all := Currencies()
	first := []string{"GBP", "USD", "EUR", "IRR", "IRT", "TRY", "AED", "SAR", "IQD", "AFN", "INR", "PKR", "JPY"}
	for i, want := range first {
		if all[i].Code != want {
			t.Fatalf("Currencies()[%d] = %s, want %s", i, all[i].Code, want)
		}
	}
	seen := map[string]bool{}
	for _, c := range all {
		if seen[c.Code] {
			t.Errorf("%s is offered twice", c.Code)
		}
		seen[c.Code] = true
		if c.Decimals != 0 && c.Decimals != 2 {
			t.Errorf("%s is offered with %d decimals; only 0 and 2 are checked end to end", c.Code, c.Decimals)
		}
		if !IsKnownCurrency(c.Code) {
			t.Errorf("IsKnownCurrency(%s) = false for an offered currency", c.Code)
		}
	}
	for _, e := range loadISOListOne(t).Entries {
		rec, _ := currencyRecordByCode(e.Code)
		if (e.Minor == "0" || e.Minor == "2") && rec.NotOffered == "" && !seen[e.Code] {
			t.Errorf("ISO currency %s (%s decimals) is not offered", e.Code, e.Minor)
		}
	}
	for _, code := range []string{"RWF", "KES", "UGX", "KRW", "NGN", "XOF", "CHF"} {
		if !IsKnownCurrency(code) {
			t.Errorf("IsKnownCurrency(%s) = false", code)
		}
	}
	// Three decimals, funds, metals and the test/no-currency codes are held
	// in the file but not offered.
	for _, code := range []string{"KWD", "BHD", "OMR", "JOD", "TND", "LYD", "CLF", "UYW", "XAU", "XXX", "XTS", "USN", "ZZZ", ""} {
		if IsKnownCurrency(code) {
			t.Errorf("IsKnownCurrency(%q) = true, want false", code)
		}
	}
}

func TestCurrency_RWFIsCurated(t *testing.T) {
	c := CurrencyByCode("rwf")
	if c.Name != "Rwandan Franc (FRw)" || c.Display != "FRw" || c.Decimals != 0 || c.Suffix {
		t.Fatalf("RWF = %+v", c)
	}
	if got := FormatMoneyWith(1500, c, "en-GB", false, CurrencyDisplaySymbol); got != "FRw 1,500" {
		t.Errorf("RWF symbol form = %q, want %q", got, "FRw 1,500")
	}
	if got := FormatMoneyWith(1500, c, "en-GB", false, CurrencyDisplayCode); got != "RWF 1,500" {
		t.Errorf("RWF code form = %q, want %q", got, "RWF 1,500")
	}
	if got := ParseMoneyMajorMust(t, "1500", c.Decimals); got != 1500 {
		t.Errorf("1500 typed on an RWF till = %d minor units, want 1500", got)
	}
	if _, err := ParseMoneyMajor("15.50", c.Decimals); err == nil {
		t.Error("a fraction must be refused on an RWF till")
	}
}

func ParseMoneyMajorMust(t *testing.T, raw string, decimals int) int64 {
	t.Helper()
	n, err := ParseMoneyMajor(raw, decimals)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A generic entry writes the ISO code before the number; it has no invented
// symbol and no denominations.
func TestCurrency_GenericEntryWritesTheCode(t *testing.T) {
	kes := CurrencyByCode("KES")
	if kes.Name != "Kenyan Shilling (KES)" || kes.Decimals != 2 || len(kes.Denominations) != 0 {
		t.Fatalf("KES = %+v", kes)
	}
	for _, mode := range []string{CurrencyDisplayAuto, CurrencyDisplaySymbol, CurrencyDisplayCode} {
		if got := FormatMoneyWith(150000, kes, "en-GB", false, mode); got != "KES 1,500.00" {
			t.Errorf("KES mode %s = %q, want %q", mode, got, "KES 1,500.00")
		}
	}
	if got := FormatMoneyWith(1500, CurrencyByCode("UGX"), "en-GB", false, CurrencyDisplayAuto); got != "UGX 1,500" {
		t.Errorf("UGX = %q, want %q", got, "UGX 1,500")
	}
}

// An amount that arrives in a currency the picker does not offer still
// formats with ISO's exponent (ut-docs#4768).
func TestCurrency_NotOfferedCodeKeepsISOExponent(t *testing.T) {
	if got := isoMinorUnits("KWD"); got != 3 {
		t.Errorf("isoMinorUnits(KWD) = %d, want 3", got)
	}
	if got := isoMinorUnits("CLF"); got != 4 {
		t.Errorf("isoMinorUnits(CLF) = %d, want 4", got)
	}
	if got := isoMinorUnits("ZZZ"); got != 2 {
		t.Errorf("isoMinorUnits(ZZZ) = %d, want 2", got)
	}
}
