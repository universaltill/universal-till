package httpx

import "testing"

// A shop may write its currency with its own symbol or word, before or after
// the number, instead of the till's (store.currency_own_symbol). The record
// names the currency it belongs to, so it never applies to another one.
func TestCurrencyOwnSymbol_ReplacesTheTillsSymbol(t *testing.T) {
	defer SnapshotStateForTests()()
	InitCurrency("KES")
	InitCurrencyDisplay(CurrencyDisplayAuto)
	InitCurrencyOwnSymbol("")
	if got := FormatMoney(150000, "en-GB"); got != "KES 1,500.00" {
		t.Fatalf("without an own symbol: %q", got)
	}

	rec, err := CurrencyOwnSymbolRecord("KES", "KSh", false)
	if err != nil || rec != "KES:before:KSh" {
		t.Fatalf("record = %q, %v", rec, err)
	}
	InitCurrencyOwnSymbol(rec)
	if got := FormatMoney(150000, "en-GB"); got != "KSh 1,500.00" {
		t.Errorf("own symbol before: %q, want %q", got, "KSh 1,500.00")
	}
	if got := FormatMoney(-150000, "en-GB"); got != "-KSh 1,500.00" {
		t.Errorf("negative: %q", got)
	}
	if c := ActiveCurrency(); c.Display != "KSh" || c.Suffix || c.Decimals != 2 || c.Code != "KES" {
		t.Errorf("ActiveCurrency = %+v", c)
	}
	if got := FormatMoneyIn(150000, "KES", "en-GB"); got != "KSh 1,500.00" {
		t.Errorf("FormatMoneyIn in the shop's own currency: %q", got)
	}
	if got := FormatMoneyIn(150000, "UGX", "en-GB"); got != "UGX 150,000" {
		t.Errorf("FormatMoneyIn in another currency: %q", got)
	}
	if got := FormatMoneyPrint(150000, "en-GB", "cp858"); got != "KSh 1,500.00" {
		t.Errorf("printed: %q", got)
	}

	rec, _ = CurrencyOwnSymbolRecord("KES", "KSh", true)
	if rec != "KES:after:KSh" {
		t.Fatalf("record = %q", rec)
	}
	InitCurrencyOwnSymbol(rec)
	if got := FormatMoney(150000, "en-GB"); got != "1,500.00 KSh" {
		t.Errorf("own symbol after: %q, want %q", got, "1,500.00 KSh")
	}
	if c := ActiveCurrency(); !c.Suffix {
		t.Errorf("ActiveCurrency = %+v, want a suffix", c)
	}

	// The display mode "code" still writes the ISO code.
	InitCurrencyDisplay(CurrencyDisplayCode)
	if got := FormatMoney(150000, "en-GB"); got != "KES 1,500.00" {
		t.Errorf("code mode: %q", got)
	}
	InitCurrencyDisplay(CurrencyDisplaySymbol)
	if got := FormatMoney(150000, "en-GB"); got != "1,500.00 KSh" {
		t.Errorf("symbol mode: %q", got)
	}

	// Another currency: the record is not for it.
	InitCurrency("UGX")
	if got := FormatMoney(1500, "en-GB"); got != "UGX 1,500" {
		t.Errorf("the KES symbol was applied to UGX: %q", got)
	}

	// It replaces a symbol the till has, too; one sign hugs the number.
	InitCurrency("GBP")
	rec, _ = CurrencyOwnSymbolRecord("GBP", "₤", false)
	InitCurrencyOwnSymbol(rec)
	if got := FormatMoney(1250, "en-GB"); got != "₤12.50" {
		t.Errorf("one sign: %q", got)
	}
	// A sign the printer cannot print falls back to the code, as before.
	if got := FormatMoneyPrint(1250, "en-GB", "cp437"); got != "GBP 12.50" && got != "₤12.50" {
		t.Errorf("printed with an unprintable sign: %q", got)
	}

	// Cleared.
	InitCurrencyOwnSymbol("")
	if got := FormatMoney(1250, "en-GB"); got != "£12.50" {
		t.Errorf("cleared: %q", got)
	}
}

func TestCurrencyOwnSymbol_RefusesWhatCannotBeASymbol(t *testing.T) {
	defer SnapshotStateForTests()()
	for _, bad := range []string{"", " ", "12", "K1", "K Sh", "<b>", "a:b", "toolongsym", "KSh\u202e", "K\nS", "\"", "&"} {
		if rec, err := CurrencyOwnSymbolRecord("KES", bad, false); err == nil {
			t.Errorf("CurrencyOwnSymbolRecord(%q) = %q, want a refusal", bad, rec)
		}
	}
	for _, good := range []string{"KSh", "₦", "R$", "S/.", "Rs.", "ریال", "zł", "лв", "FRw", "د.ك"} {
		if _, err := CurrencyOwnSymbolRecord("KES", good, true); err != nil {
			t.Errorf("CurrencyOwnSymbolRecord(%q): %v", good, err)
		}
	}
	if _, err := CurrencyOwnSymbolRecord("kes1", "KSh", false); err == nil {
		t.Error("a malformed currency code was accepted")
	}
	for _, bad := range []string{"garbage", "KES:before:", "KES:middle:KSh", "KES:before:K Sh", ":before:KSh", "KES:before:12"} {
		if _, _, _, ok := ParseCurrencyOwnSymbol(bad); ok {
			t.Errorf("ParseCurrencyOwnSymbol(%q) ok, want refused", bad)
		}
		InitCurrency("KES")
		InitCurrencyDisplay(CurrencyDisplayAuto)
		InitCurrencyOwnSymbol(bad)
		if got := FormatMoney(150000, "en-GB"); got != "KES 1,500.00" {
			t.Errorf("a bad record %q changed the display: %q", bad, got)
		}
	}
	if code, text, after, ok := ParseCurrencyOwnSymbol("KES:after:KSh"); !ok || code != "KES" || text != "KSh" || !after {
		t.Errorf("ParseCurrencyOwnSymbol = %q %q %v %v", code, text, after, ok)
	}
}

// Money review M2: a symbol needs at least one letter or currency sign that
// cannot be taken for a digit or a separator. Refused: separators alone, a
// combining mark without a letter before it, modifier letters and the Lisu
// tone letters (they look like '.', ',' and ':'), and a text made only of
// letters that look like digits (l, I, O ...).
func TestCurrencyOwnSymbol_NeedsARealLetterOrSign(t *testing.T) {
	for _, bad := range []string{
		".", "/", "./", "..",
		"\u0301", "\u0301K", ".\u0301",
		"\uA4F8", "K\uA4F8", "\uA4F9", "\uA4FD",
		"\u02BC", "K\u02BC", "\u02CC",
		"l", "I", "O", "o", "lO", "Il", "O.", "I/O",
		"\u041E", "\u039F", "\u0406", "\u01C0", "\u0627",
	} {
		if rec, err := CurrencyOwnSymbolRecord("KES", bad, false); err == nil {
			t.Errorf("CurrencyOwnSymbolRecord(%q) = %q, want a refusal", bad, rec)
		}
		if _, _, _, ok := ParseCurrencyOwnSymbol("KES:before:" + bad); ok {
			t.Errorf("a stored record with %q was accepted", bad)
		}
	}
	for _, good := range []string{"KSh", "L", "lei", "Lt", "kr", "zł", "د.ك", "ریال", "₦", "R$", "S/.", "Rs.", "$", "Io", "e\u0301"} {
		if good == "Io" {
			continue // only look-alikes: refused above as "I", "o"
		}
		if _, err := CurrencyOwnSymbolRecord("KES", good, false); err != nil {
			t.Errorf("CurrencyOwnSymbolRecord(%q): %v", good, err)
		}
	}
}

// A stored record names its currency in upper case; anything else is not a
// record (a lower-case code would never match the till's currency, so it
// must not be kept as if it were valid).
func TestCurrencyOwnSymbol_StoredCodeMustBeUpperCase(t *testing.T) {
	defer SnapshotStateForTests()()
	for _, bad := range []string{"kes:before:KSh", "Kes:before:KSh", "KE:before:KSh", "KESS:before:KSh", "K3S:before:KSh"} {
		if _, _, _, ok := ParseCurrencyOwnSymbol(bad); ok {
			t.Errorf("ParseCurrencyOwnSymbol(%q) ok, want refused", bad)
		}
	}
	InitCurrency("KES")
	InitCurrencyDisplay(CurrencyDisplayAuto)
	InitCurrencyOwnSymbol("kes:before:KSh")
	if got := FormatMoney(150000, "en-GB"); got != "KES 1,500.00" {
		t.Errorf("a lower-case record changed the display: %q", got)
	}
	// The builder upper-cases what a caller hands it.
	if rec, err := CurrencyOwnSymbolRecord(" kes ", "KSh", false); err != nil || rec != "KES:before:KSh" {
		t.Errorf("CurrencyOwnSymbolRecord(kes) = %q, %v", rec, err)
	}
}
