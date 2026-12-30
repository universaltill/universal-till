package httpx

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The currency sign's place, its space and the decimal mark come from the
// language, per Unicode CLDR 49.1.0 (testdata/cldr-49-currency-patterns.json
// names the package and its checksum). A German shop writes "4,32 €".

const nbsp = "\u00a0"

type cldrRow struct{ Pattern, Decimal, Group string }

func loadCLDR(t *testing.T) map[string]cldrRow {
	t.Helper()
	raw, err := os.ReadFile("testdata/cldr-49-currency-patterns.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct{ Locales map[string]cldrRow }
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Locales) < 600 {
		t.Fatalf("only %d locales in the CLDR extract", len(f.Locales))
	}
	return f.Locales
}

// cldrWant writes 4.32 with sign by the locale's own CLDR pattern.
func cldrWant(row cldrRow, sign string) string {
	p := strings.NewReplacer("\u200e", "", "\u200f", "", "\u061c", "",
		"\u202f", "\u00a0", // Esperanto and Venetian ask for the narrow no-break space; the till uses one kind
	).Replace(row.Pattern)
	p, _, _ = strings.Cut(p, ";")
	first, last := strings.IndexAny(p, "#0"), strings.LastIndex(p, "0")
	p = p[:first] + "NUM" + p[last+1:]
	return strings.Replace(p, "\u00a4", sign, 1)
}

func TestMoneyPlacement_EveryCLDRLocale(t *testing.T) {
	eur := CurrencyInfo{Code: "EUR", Display: "€", Decimals: 2}
	for loc, row := range loadCLDR(t) {
		want := cldrWant(row, "€")
		if loc == "pt" {
			want = "NUM" + nbsp + "€" // the till's "pt" is pt-PT; pt-BR has its own row
		}
		after, gap := moneyPlacement(eur, loc)
		got := "€" + gap + "NUM"
		if after {
			got = "NUM" + gap + "€"
		}
		if got != want {
			t.Errorf("%s: %q, CLDR %q", loc, got, want)
		}
	}
	for loc, want := range map[string]bool{"de-DE": true, "de_DE": true, "DE": true, "pt-BR": false, "es-MX": false, "es-ES": true, "zh_Hans": false, "": false, "xx": false} {
		if after, _ := moneyPlacement(eur, loc); after != want {
			t.Errorf("%q: after=%v, want %v", loc, after, want)
		}
	}
}

// Every language the till ships or presets, spelled out.
func TestFormatMoney_SignFollowsTheLanguage(t *testing.T) {
	defer SnapshotStateForTests()()
	cases := []struct{ cur, loc, want, neg string }{
		{"EUR", "de-DE", "1.234,56" + nbsp + "€", "-1.234,56" + nbsp + "€"},
		{"EUR", "de", "1.234,56" + nbsp + "€", "-1.234,56" + nbsp + "€"},
		{"EUR", "fr-FR", "1 234,56" + nbsp + "€", "-1 234,56" + nbsp + "€"},
		{"EUR", "es-ES", "1.234,56" + nbsp + "€", "-1.234,56" + nbsp + "€"},
		{"EUR", "it-IT", "1.234,56" + nbsp + "€", "-1.234,56" + nbsp + "€"},
		{"EUR", "pt-PT", "1 234,56" + nbsp + "€", "-1 234,56" + nbsp + "€"},
		{"EUR", "el-GR", "1.234,56" + nbsp + "€", "-1.234,56" + nbsp + "€"},
		{"EUR", "nl-NL", "€" + nbsp + "1.234,56", "-€" + nbsp + "1.234,56"},
		{"EUR", "de-AT", "€" + nbsp + "1.234,56", "-€" + nbsp + "1.234,56"},
		{"EUR", "ar-SA", "١٬٢٣٤٫٥٦" + nbsp + "€", "-١٬٢٣٤٫٥٦" + nbsp + "€"},
		{"EUR", "fa-IR", "€۱٬۲۳۴٫۵۶", "-€۱٬۲۳۴٫۵۶"},
		{"TRY", "tr-TR", "₺1.234,56", "-₺1.234,56"},
		{"EUR", "en-GB", "€1,234.56", "-€1,234.56"},
		{"GBP", "en-GB", "£1,234.56", "-£1,234.56"},
		{"USD", "en-US", "$1,234.56", "-$1,234.56"},
		{"USD", "zh-Hans", "$1,234.56", "-$1,234.56"},
		{"USD", "ms-MY", "$1,234.56", "-$1,234.56"},
		{"USD", "de-DE", "1.234,56" + nbsp + "$", "-1.234,56" + nbsp + "$"},
		// no decimals and three decimals; an ISO code takes the sign's place
		{"JPY", "de-DE", "123.456" + nbsp + "¥", "-123.456" + nbsp + "¥"},
		{"KWD", "de-DE", "123,456" + nbsp + "KWD", "-123,456" + nbsp + "KWD"},
		{"KWD", "en-GB", "KWD 123.456", "-KWD 123.456"},
		{"KES", "de-DE", "1.234,56" + nbsp + "KES", "-1.234,56" + nbsp + "KES"},
	}
	for _, c := range cases {
		InitCurrency(c.cur)
		if got := FormatMoney(123456, c.loc); got != c.want {
			t.Errorf("%s %s: %q, want %q", c.cur, c.loc, got, c.want)
		}
		if got := FormatMoney(-123456, c.loc); got != c.neg {
			t.Errorf("%s %s negative: %q, want %q", c.cur, c.loc, got, c.neg)
		}
		if got := FormatMoneyIn(123456, c.cur, c.loc); got != c.want {
			t.Errorf("FormatMoneyIn %s %s: %q, want %q", c.cur, c.loc, got, c.want)
		}
	}
}

func TestFormatMoney_EveryCurrencyFollowsTheLanguage(t *testing.T) {
	defer SnapshotStateForTests()()
	InitCurrencyOwnSymbol("")
	for _, c := range Currencies() {
		for _, mode := range []string{"auto", "symbol", "code"} {
			InitCurrency(c.Code)
			InitCurrencyDisplay(mode)
			sign := strings.TrimSpace(ActiveCurrency().Display)
			if got := FormatMoney(1234567, "de-DE"); !strings.HasSuffix(got, nbsp+sign) {
				t.Errorf("%s/%s de: %q does not end in the sign %q", c.Code, mode, got, sign)
			}
			if got := FormatMoneyPrint(1234567, "de-DE", "cp858"); strings.ContainsAny(got, "\u00a0\u202f") || !strings.Contains(got, " ") {
				t.Errorf("%s/%s print: %q must use a plain space", c.Code, mode, got)
			}
		}
	}
}

// A position the shop chose itself stays where the shop put it.
func TestFormatMoney_OwnSymbolPositionWins(t *testing.T) {
	defer SnapshotStateForTests()()
	InitCurrency("EUR")
	InitCurrencyOwnSymbol("EUR:before:€")
	if got := FormatMoney(432, "de-DE"); got != "€4,32" {
		t.Errorf("before: %q", got)
	}
	InitCurrencyOwnSymbol("EUR:after:€")
	if got := FormatMoney(432, "en-GB"); got != "4.32 €" {
		t.Errorf("after: %q", got)
	}
	InitCurrencyOwnSymbol("EUR:before:€")
	InitCurrencyDisplay(CurrencyDisplayCode)
	if got := FormatMoney(432, "de-DE"); got != "4,32"+nbsp+"EUR" {
		t.Errorf("code form ignores the own symbol: %q", got)
	}
}

// Paper: a plain space, the code when the page has no sign, and right-to-left
// languages unchanged (the paper is drawn left to right, without bidi).
func TestFormatMoneyPrint_SignFollowsTheLanguage(t *testing.T) {
	defer SnapshotStateForTests()()
	for _, c := range []struct{ cur, loc, charset, want string }{
		{"EUR", "de-DE", "cp858", "4,32 €"},
		{"EUR", "de-DE", "utf8", "4,32 €"},
		{"EUR", "de-DE", "ascii", "4,32 EUR"},
		{"EUR", "nl-NL", "cp858", "€ 4,32"},
		{"EUR", "ar-SA", "utf8", "€4.32"},
		{"AED", "ar-AE", "utf8", "AED 4.32"},
		{"EUR", "en-GB", "cp858", "€4.32"},
	} {
		InitCurrency(c.cur)
		if got := FormatMoneyPrint(432, c.loc, c.charset); got != c.want {
			t.Errorf("%s %s %s: %q, want %q", c.cur, c.loc, c.charset, got, c.want)
		}
	}
}

// cldrMark is one CLDR separator as the till writes it: one kind of space and
// apostrophe, and the marks of other scripts as the ASCII ones that
// LocalizeDigits turns back.
func cldrMark(s string) string {
	return strings.NewReplacer("\u00a0", " ", "\u202f", " ", "\u2019", "'", "\u066c", ",", "\u2e41", ",", "\u060c", ",", "\u066b", ".").Replace(s)
}

// ut-docs#9004: the region counts too, for every language pack that can come.
func TestNumberSeparators_EveryCLDRLocale(t *testing.T) {
	rows := loadCLDR(t)
	rows["pt-BR"], rows["pt"] = rows["pt"], rows["pt-PT"] // the till's "pt" is pt-PT
	for loc, row := range rows {
		want := cldrMark(row.Group) + cldrMark(row.Decimal)
		if localeDigits(loc) != nil {
			want = ",." // written with the locale's own digits and marks
		}
		for _, tag := range []string{loc, strings.ToLower(loc), strings.ReplaceAll(loc, "-", "_")} {
			if th, dec := numberSeparators(tag); string([]byte{th, dec}) != want {
				t.Errorf("%s: %q, CLDR %q", tag, string([]byte{th, dec}), want)
			}
		}
	}
	for tag, want := range map[string]string{"de-DE": ".,", "es-ES": ".,", "zh-Hans-SG": ",.", "xx": ",.", "": ",."} {
		if th, dec := numberSeparators(tag); string([]byte{th, dec}) != want {
			t.Errorf("%q: %q, want %q", tag, string([]byte{th, dec}), want)
		}
	}
}

func TestRegionalSeparators_ScreenPaperAndTypedAmounts(t *testing.T) {
	defer SnapshotStateForTests()()
	for _, c := range []struct{ cur, loc, screen, paper, percent, typed string }{
		{"MXN", "es-mx", "MXN 1,234,567.89", "MXN 1,234,567.89", "7.50 %", "4.32"},
		{"CHF", "de-ch", "CHF" + nbsp + "1'234'567.89", "CHF 1'234'567.89", "7.50 %", "4.32"},
		{"CHF", "fr-ch", "1'234'567.89" + nbsp + "CHF", "1'234'567.89 CHF", "7.50 %", "4.32"},
		{"BRL", "pt-br", "BRL" + nbsp + "1.234.567,89", "BRL 1.234.567,89", "7,50%", "4,32"},
		{"EUR", "ar-ma", "١٬٢٣٤٬٥٦٧٫٨٩" + nbsp + "€", "€1,234,567.89", "7.50%", "4.32"},
	} {
		InitCurrency(c.cur)
		if got := FormatMoney(123456789, c.loc); got != c.screen {
			t.Errorf("%s screen: %q, want %q", c.loc, got, c.screen)
		}
		if got := FormatMoneyPrint(123456789, c.loc, "cp858"); got != c.paper {
			t.Errorf("%s paper: %q, want %q", c.loc, got, c.paper)
		}
		if got := FormatPercentBP(750, c.loc); got != c.percent {
			t.Errorf("%s percent: %q, want %q", c.loc, got, c.percent)
		}
		if got := LocalizeMajor("4.32", c.loc); got != c.typed {
			t.Errorf("%s typed: %q, want %q", c.loc, got, c.typed)
		}
	}
	// Three decimals: the region's own decimal mark is read, the other one is
	// its thousands mark and refused.
	for loc, own := range map[string]string{"es-mx": "1.250", "es-es": "1,250", "de-ch": "1.250", "de-at": "1,250"} {
		other := strings.NewReplacer(",", ".", ".", ",").Replace(own)
		if got, err := ParseMoneyMajorIn(own, 3, loc); err != nil || got != 1250 {
			t.Errorf("%s: %q read as %d, %v", loc, own, got, err)
		}
		if got, err := ParseMoneyMajorIn(other, 3, loc); err == nil {
			t.Errorf("%s: %q read as %d, want it refused", loc, other, got)
		}
	}
}

// The printed invoice keeps the locale's digits; the sign's place and the
// space are those of paper.
func TestFormatMoneyPaper(t *testing.T) {
	defer SnapshotStateForTests()()
	InitCurrency("EUR")
	for loc, want := range map[string]string{"de-DE": "-4,32 €", "ar-SA": "-€٤٫٣٢", "fa-IR": "-€۴٫۳۲", "en-GB": "-€4.32"} {
		if got := FormatMoneyPaper(-432, loc); got != want {
			t.Errorf("%s: %q, want %q", loc, got, want)
		}
	}
}

// A printer without the shop's own symbol prints the code, in the place the
// shop chose, in every language.
func TestFormatMoneyPrint_OwnPositionHoldsForTheCode(t *testing.T) {
	defer SnapshotStateForTests()()
	InitCurrency("EUR")
	for _, c := range []struct{ place, loc, want string }{
		{"before", "de-DE", "EUR 4,32"},
		{"after", "de-DE", "4,32 EUR"},
		{"before", "en-GB", "EUR 4.32"},
		{"after", "en-GB", "4.32 EUR"},
	} {
		InitCurrencyOwnSymbol("EUR:" + c.place + ":€")
		if got := FormatMoneyPrint(432, c.loc, "ascii"); got != c.want {
			t.Errorf("%s in %s: %q, want %q", c.place, c.loc, got, c.want)
		}
	}
}

// A one-character sign after the number needs the same isolate as a code; an
// Arabic-script word has its own direction and stays bare.
func TestFormatMoneyDisplay_ArabicSignAfterIsIsolated(t *testing.T) {
	defer SnapshotStateForTests()()
	InitCurrency("EUR")
	if got, want := FormatMoneyDisplay(1250, "ar"), "\u2067١٢٫٥٠\u00a0€\u2069"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
	InitCurrency("IRR")
	InitCurrencyDisplay(CurrencyDisplaySymbol)
	if got := FormatMoneyDisplay(-1250, "fa"); strings.ContainsAny(got, "\u2066\u2067\u2069") {
		t.Errorf("own word: %q", got)
	}
}

// Regional language packs name their language in small letters (ut-docs#8880).
func TestFormatMoneyDisplay_RegionalCodeInSmallLetters(t *testing.T) {
	defer SnapshotStateForTests()()
	InitCurrency("EUR")
	for _, loc := range []string{"ar-QA", "ar-AE", "de-AT", "de-CH", "pt-BR", "es-MX", "en-IN", "fa-AF", "zh-Hant"} {
		if got, want := FormatMoneyDisplay(-123456789, strings.ToLower(loc)), FormatMoneyDisplay(-123456789, loc); got != want {
			t.Errorf("%s: %q in small letters, %q otherwise", loc, got, want)
		}
	}
	for loc, want := range map[string]string{"de-at": "€" + nbsp + "4,32", "pt-br": "€" + nbsp + "4,32", "ar-qa": "\u2067٤٫٣٢" + nbsp + "€\u2069"} {
		if got := FormatMoneyDisplay(432, loc); got != want {
			t.Errorf("%s: %q, want %q", loc, got, want)
		}
	}
}
