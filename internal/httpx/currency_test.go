package httpx

import (
	"regexp"
	"testing"

	moneypkg "github.com/universaltill/universal-till/internal/money"
)

func TestFormatMoney(t *testing.T) {
	// These pin the symbol forms; auto mode is covered in currency_display_test.go.
	InitCurrencyDisplay("symbol")
	defer InitCurrencyDisplay("")
	cases := []struct {
		code, locale string
		minor        int64
		want         string
	}{
		// 2-decimal symbol prefix
		{"GBP", "en-US", 123, "£1.23"},
		{"GBP", "en-US", 1234567, "£12,345.67"},
		// ut-docs#3880: the sign leads the whole amount, symbol included
		// (CLDR en/ja/tr: "-£42.50", "-¥300"), never "£-0.50".
		{"GBP", "en-US", -50, "-£0.50"},
		{"GBP", "en-GB", -4250, "-£42.50"},
		{"GBP", "en-US", -1234567, "-£12,345.67"},
		{"EUR", "de-DE", -4250, "-42,50\u00a0€"},
		{"EUR", "de-DE", -123456, "-1.234,56\u00a0€"},
		{"TRY", "tr-TR", -4250, "-₺42,50"},
		{"JPY", "en-US", -300, "-¥300"},
		{"JPY", "fa", -300, "-¥۳۰۰"},
		{"JPY", "ar", -300, "-٣٠٠\u00a0¥"},
		{"KWD", "fa", -50, "-KWD ۰٫۰۵۰"},
		{"IRR", "fa", -12345, "-۱۲٬۳۴۵ ریال"},
		{"XYZ", "en-US", -199, "-XYZ 1.99"},
		// rial: no subunit, word AFTER the number (renders left of the
		// digits in RTL text), Persian digits under a fa locale
		{"IRR", "fa", 12345, "۱۲٬۳۴۵ ریال"},
		{"IRR", "en-US", 12345, "12,345 ریال"},
		// toman: also no subunit — 1 toman = 10 rials, never /100
		{"IRT", "fa", 5000, "۵٬۰۰۰ تومان"},
		// 0-decimal prefix currency
		{"JPY", "en-US", 1500, "¥1,500"},
		// unknown code falls back to CODE + 2 decimals
		{"XYZ", "en-US", 199, "XYZ 1.99"},
	}
	for _, c := range cases {
		InitCurrency(c.code)
		if got := FormatMoney(c.minor, c.locale); got != c.want {
			t.Errorf("FormatMoney(%d) %s/%s = %q, want %q", c.minor, c.code, c.locale, got, c.want)
		}
	}
	InitCurrency("GBP")
}

// ut-docs#3880: on screen, an RTL locale renders a negative prefix-symbol
// amount as one left-to-right unit (LRI ... PDI) so the sign sits left of
// the symbol for every currency, the way CLDR's fa format forces LTR with
// an LRM. Without the isolate the bidi algorithm resolves "-" and "¥" to
// the paragraph's RTL direction and "¥-۳۰۰" displayed as "۳۰۰-¥" while
// "KWD -۰٫۰۵" kept its order. A suffix amount ("-۱۲٬۳۴۵ ریال") already
// reads sign-first right to left with the word where a positive amount has
// it, so it is never wrapped; nor is an LTR locale. A symbol after the number
// (Arabic) is one right-to-left isolate (ut-docs#8976).
// FormatMoney itself stays free of bidi controls: it also feeds the ESC/POS
// invoice raster, which has no bidi handling.
func TestFormatMoneyDisplay(t *testing.T) {
	// These pin the symbol forms; auto mode is covered in currency_display_test.go.
	InitCurrencyDisplay("symbol")
	defer InitCurrencyDisplay("")
	const lri, pdi = "\u2066", "\u2069"
	cases := []struct {
		code, locale string
		minor        int64
		want         string
	}{
		{"JPY", "fa", -300, lri + "-¥۳۰۰" + pdi},
		{"JPY", "ar", -300, "\u2067-٣٠٠\u00a0¥\u2069"},
		{"KWD", "fa", -50, lri + "-KWD ۰٫۰۵۰" + pdi},
		{"GBP", "fa-IR", -4250, lri + "-£۴۲٫۵۰" + pdi},
		{"IRR", "fa", -12345, "-۱۲٬۳۴۵ ریال"},
		{"JPY", "fa", 300, "¥۳۰۰"},
		{"GBP", "en-GB", -4250, "-£42.50"},
		{"EUR", "de-DE", -4250, "-42,50\u00a0€"},
	}
	for _, c := range cases {
		InitCurrency(c.code)
		if got := FormatMoneyDisplay(c.minor, c.locale); got != c.want {
			t.Errorf("FormatMoneyDisplay(%d) %s/%s = %q, want %q", c.minor, c.code, c.locale, got, c.want)
		}
	}
	InitCurrency("GBP")
}

// ut-docs#1274: FormatMajorPlain is the currency-decimals-aware replacement
// for a hardcoded `%d.%02d` against `/100` (shifts_page.go's
// CarryForwardDisplay before this fix) — plain digits only, no symbol, no
// thousands grouping, no locale digit substitution, since it feeds an
// editable decimal-mode input's value attribute that window.utCurrency
// .toMinor() parses back, not a read-only display.
func TestFormatMajorPlain(t *testing.T) {
	cases := []struct {
		minor    int64
		decimals int
		want     string
	}{
		{123, 2, "1.23"},
		{5, 2, "0.05"},
		{-50, 2, "-0.50"},
		// the single most common real input -- every fresh shift-open on a
		// GBP shop with no carry-forward renders exactly this.
		{0, 2, "0.00"},
		// 0-decimal: minor units ARE major units, never divided by 100.
		{500, 0, "500"},
		{-500, 0, "-500"},
		{0, 0, "0"},
		// no thousands grouping, unlike FormatMoney -- this feeds a
		// pattern="[0-9]+(\.[0-9]{1,2})?"-validated input, which a comma
		// would fail.
		{1234567, 2, "12345.67"},
		// generic over decimals, not hardcoded to {0,2} -- the registry only
		// holds those two today, but a future 3-decimal currency
		// (KWD/BHD/OMR) must round-trip through this correctly too.
		{1234, 3, "1.234"},
	}
	for _, c := range cases {
		if got := FormatMajorPlain(c.minor, c.decimals); got != c.want {
			t.Errorf("FormatMajorPlain(%d, %d) = %q, want %q", c.minor, c.decimals, got, c.want)
		}
	}
}

// ut-docs#1274: MoneyPattern/MoneyPlaceholder replace 7 duplicated
// {{ if eq currency.Decimals 0 }}…{{ else }}…{1,2}…{{ end }} ternaries
// across shifts.html/reports_tab_tips.html -- generic over decimals (not
// hardcoded to {1,2}), so a future 3-decimal currency (KWD/BHD/OMR) doesn't
// need every call site updated in lockstep to avoid rejecting valid input.
func TestMoneyPattern(t *testing.T) {
	cases := []struct {
		decimals int
		want     string
	}{
		{0, `[0-9]+`},
		{2, `[0-9]+(\.[0-9]{1,2})?`},
		{3, `[0-9]+(\.[0-9]{1,3})?`},
	}
	for _, c := range cases {
		if got := MoneyPattern(c.decimals); got != c.want {
			t.Errorf("MoneyPattern(%d) = %q, want %q", c.decimals, got, c.want)
		}
	}
}

func TestMoneyPlaceholder(t *testing.T) {
	cases := []struct {
		decimals int
		example  int64
		want     string
	}{
		{0, 0, "0"},
		{2, 0, "0.00"},
		{0, 50, "50"},
		{2, 50, "50.00"},
		{3, 50, "50.000"},
		// negative example (adjustment/payout field's placeholder).
		{2, -50, "-50.00"},
		{0, -50, "-50"},
	}
	for _, c := range cases {
		if got := MoneyPlaceholder(c.decimals, c.example); got != c.want {
			t.Errorf("MoneyPlaceholder(%d, %d) = %q, want %q", c.decimals, c.example, got, c.want)
		}
	}
}

// ut-docs#1274 review finding: MoneyPattern/MoneyPlaceholder returning a
// plain string, substituted inside a hand-written `pattern="{{ ... }}"`,
// gets its own '+' HTML-entity-escaped to "&#43;" by html/template's
// contextual auto-escaper -- harmless to a real browser (attribute values
// are entity-decoded before use) but it breaks a literal-`+` grep/test and
// is surprising. MoneyPatternAttr/MoneyPlaceholderAttr produce the WHOLE
// attribute as template.HTMLAttr instead, which bypasses that escaping --
// confirmed via the rendered-page tests in shifts_page_test.go /
// reports_page_test.go (which assert on a literal `pattern="[0-9]+"` in
// the actual HTTP response body); these two just pin the attribute text
// itself, including the signed/negative variants.
func TestMoneyPatternAttr(t *testing.T) {
	cases := []struct {
		decimals int
		signed   bool
		want     string
	}{
		{0, false, `pattern="[0-9]+"`},
		{2, false, `pattern="[0-9]+(\.[0-9]{1,2})?"`},
		{0, true, `pattern="-?[0-9]+"`},
		{2, true, `pattern="-?[0-9]+(\.[0-9]{1,2})?"`},
	}
	for _, c := range cases {
		if got := string(MoneyPatternAttr(c.decimals, c.signed)); got != c.want {
			t.Errorf("MoneyPatternAttr(%d, %v) = %q, want %q", c.decimals, c.signed, got, c.want)
		}
	}
}

// ut-docs#2815: fields whose value is converted client-side by
// window.utCurrency.toMinor (the item editor's variant price/cost grid)
// accept either decimal separator, so a German/Turkish keyboard's "3,50"
// passes native validation instead of blocking the Save.
func TestMoneyPatternLocalAttr(t *testing.T) {
	cases := []struct {
		decimals int
		signed   bool
		want     string
	}{
		{0, false, `pattern="[0-9٠-٩۰-۹]+" data-money-local`},
		{2, false, `pattern="[0-9٠-٩۰-۹]+([.,٫][0-9٠-٩۰-۹]{1,2})?" data-money-local`},
		// ut-docs#2925: the shift adjustment is signed.
		{2, true, `pattern="-?[0-9٠-٩۰-۹]+([.,٫][0-9٠-٩۰-۹]{1,2})?" data-money-local`},
		{0, true, `pattern="-?[0-9٠-٩۰-۹]+" data-money-local`},
	}
	for _, c := range cases {
		if got := string(MoneyPatternLocalAttrIn(c.decimals, c.signed, "")); got != c.want {
			t.Errorf("MoneyPatternLocalAttr(%d, %v) = %q, want %q", c.decimals, c.signed, got, c.want)
		}
	}
	re := regexp.MustCompile(`^(?:` + MoneyPatternLocalIn(2, "") + `)$`)
	for _, ok := range []string{"3", "3.50", "3,50", "3,5"} {
		if !re.MatchString(ok) {
			t.Errorf("%q should match", ok)
		}
	}
	for _, bad := range []string{"3,500", "3.5.0", "1,234.50", "", "abc"} {
		if re.MatchString(bad) {
			t.Errorf("%q should not match", bad)
		}
	}
}

func TestMoneyPlaceholderAttr(t *testing.T) {
	cases := []struct {
		decimals int
		example  int64
		want     string
	}{
		{0, 0, `placeholder="0"`},
		{2, 0, `placeholder="0.00"`},
		{2, -50, `placeholder="-50.00"`},
	}
	for _, c := range cases {
		if got := string(MoneyPlaceholderAttr(c.decimals, c.example)); got != c.want {
			t.Errorf("MoneyPlaceholderAttr(%d, %d) = %q, want %q", c.decimals, c.example, got, c.want)
		}
	}
}

// ut-docs#1291: the shift-close cash-count grid (shifts.html's #denom-grid)
// used to hardcode GBP physical note/coin denominations regardless of shop
// currency. The thirteen first curated entries must carry their own real
// denominations list, strictly descending (largest first, the order the grid
// renders in) — an empty or unsorted list would silently regress a
// currency's count-protocol grid to nothing, or render it in a confusing
// order. Every other entry (the rest of ISO 4217, and RWF until its list is
// verified at the source) may have none: shift close then asks for the
// counted total only (TestShiftsPage_NoDenominationGridWithoutDenominations).
func TestCurrencyRegistry_DenominationsPresentAndDescending(t *testing.T) {
	for n, c := range Currencies() {
		if len(c.Denominations) == 0 {
			if n < 13 {
				t.Errorf("%s: Denominations is empty", c.Code)
			}
			continue
		}
		for i, d := range c.Denominations {
			if d <= 0 {
				t.Errorf("%s: Denominations[%d] = %d, want > 0", c.Code, i, d)
			}
			if i > 0 && d >= c.Denominations[i-1] {
				t.Errorf("%s: Denominations not strictly descending at index %d (%d >= %d)", c.Code, i, d, c.Denominations[i-1])
			}
		}
	}
}

// CurrencyByCode's unknown-code fallback (ut-docs#970) must not silently
// fabricate a plausible-looking Denominations slice either — nil is the
// honest answer, same spirit as the fallback's other zero-value fields.
func TestCurrencyByCode_UnknownCodeHasNoDenominations(t *testing.T) {
	if got := CurrencyByCode("XYZ").Denominations; got != nil {
		t.Errorf("CurrencyByCode(unknown).Denominations = %v, want nil", got)
	}
}

func TestLocalizeDigits(t *testing.T) {
	if got := LocalizeDigits("12,345.60", "fa-IR"); got != "۱۲٬۳۴۵٫۶۰" {
		t.Errorf("fa digits = %q", got)
	}
	if got := LocalizeDigits("12,345.60", "ar"); got != "١٢٬٣٤٥٫٦٠" {
		t.Errorf("ar digits = %q", got)
	}
	if got := LocalizeDigits("12,345.60", "en-US"); got != "12,345.60" {
		t.Errorf("latin passthrough = %q", got)
	}
}

// ut-docs#1130: de-DE grouping (period thousands, comma decimal) vs.
// GB/US (comma thousands, period decimal) — the gap this card closes.
// Also covers every one of this product's unconditionally-preset country
// defaults (ES/IT/NL/TR share DE's period-thousands/comma-decimal
// convention, FR uses a space) — review finding: a table with only DE
// listed left every other European default, and TR specifically (a
// BUNDLED UI locale, not just a plugin-supplied one), still wrong. Also a
// regression check that the pre-existing fa/ur/ps/ar digit substitution
// (TestFormatMoney/TestLocalizeDigits above) is genuinely unaffected by
// the new locale-driven grouping: none of those locales are in any
// non-default numberSeparators family, so they still get the same
// comma/period pair they always did, before LocalizeDigits does its own
// glyph substitution on top.
func TestFormatMoney_LocaleGrouping(t *testing.T) {
	InitCurrency("EUR")
	cases := []struct{ locale, want string }{
		{"de-DE", "1.234,56\u00a0€"},
		{"de", "1.234,56\u00a0€"}, // bare language tag, no region — same family
		{"es-ES", "1.234,56\u00a0€"},
		{"it-IT", "1.234,56\u00a0€"},
		{"nl-NL", "€\u00a01.234,56"},
		{"tr", "€1.234,56"}, // bundled UI locale — must NOT keep the default
		{"fr-FR", "1 234,56\u00a0€"},
		// ut-docs#2964: pt-PT follows CLDR's space-grouped, comma-decimal
		// convention, the same family as fr.
		{"pt-PT", "1 234,56\u00a0€"},
		{"pt", "1 234,56\u00a0€"},
		{"en-GB", "€1,234.56"},
		{"en-US", "€1,234.56"},
		{"en", "€1,234.56"}, // unlisted locale keeps the international default
	}
	for _, c := range cases {
		if got := FormatMoney(123456, c.locale); got != c.want {
			t.Errorf("FormatMoney(123456, %s) = %q, want %q", c.locale, got, c.want)
		}
	}
	InitCurrency("GBP")
}

// FormatMoneyPrint: same grouping convention as FormatMoney, but digit
// shape is always Latin — the ESC/POS receipt path (buildReceiptDoc) needs
// this because non-Latin numeral glyphs need bitmap mode to print (spec).
func TestFormatMoneyPrint_LatinDigitsAndGrouping(t *testing.T) {
	// These pin the symbol forms; auto mode is covered in currency_display_test.go.
	InitCurrencyDisplay("symbol")
	defer InitCurrencyDisplay("")
	InitCurrency("EUR")
	if got := FormatMoneyPrint(123456, "de-DE", "utf8"); got != "1.234,56 €" {
		t.Errorf("FormatMoneyPrint de-DE = %q", got)
	}
	// fa would digit-substitute under FormatMoney; the print variant must not.
	InitCurrency("IRR")
	if got := FormatMoneyPrint(12345, "fa", "utf8"); got != "IRR 12,345" {
		t.Errorf("FormatMoneyPrint fa = %q, want Latin digits and the code (no Arabic glyphs on a thermal head)", got)
	}
	InitCurrency("GBP")
}

func TestFormatQty(t *testing.T) {
	if got := FormatQty(1234.5, "de-DE"); got != "1.234,5" {
		t.Errorf("FormatQty de-DE = %q", got)
	}
	if got := FormatQty(1234.5, "pt-PT"); got != "1 234,5" {
		t.Errorf("FormatQty pt-PT = %q", got)
	}
	if got := FormatQty(1.5, "en-GB"); got != "1.5" {
		t.Errorf("FormatQty en-GB = %q", got)
	}
	if got := FormatQty(1.5, "fa"); got != "۱٫۵" {
		t.Errorf("FormatQty fa = %q", got)
	}
	if got := FormatQtyLatin(1.5, "fa"); got != "1.5" {
		t.Errorf("FormatQtyLatin fa = %q, want Latin digits", got)
	}
}

// ut-docs#1632: en-IN/ur-PK group digits the Indian way — the last 3 digits
// as one group, then every 2 digits leftward ("123456789" ->
// "12,34,56,789") — a different grouping WIDTH, not just a different
// separator byte, so this exercises a real branch in formatGrouped, not
// just numberSeparators' table. ur-PK also digit-substitutes (base
// language "ur" -> the Persian/Extended-Arabic-Indic set, same as fa) —
// covering that the two mechanisms compose correctly, same as the
// existing fa/ar regression checks above.
func TestFormatMoney_IndianGrouping(t *testing.T) {
	// These pin the symbol forms; auto mode is covered in currency_display_test.go.
	InitCurrencyDisplay("symbol")
	defer InitCurrencyDisplay("")
	InitCurrency("INR")
	cases := []struct {
		locale string
		minor  int64
		want   string
	}{
		{"en-IN", 12345678900, "₹12,34,56,789.00"}, // 9-digit group before decimals
		{"en-IN", 12345600, "₹1,23,456.00"},        // issue's own example, 6-digit
		{"en-IN", 123400, "₹1,234.00"},             // 4 digits before the trailing 3 - no head group
		{"en-IN", 12300, "₹123.00"},                // <=3 digits - no grouping at all
	}
	for _, c := range cases {
		if got := FormatMoney(c.minor, c.locale); got != c.want {
			t.Errorf("FormatMoney(%d, %s) = %q, want %q", c.minor, c.locale, got, c.want)
		}
	}
	InitCurrency("PKR")
	// ur-PK: same Indian grouping, PLUS digit substitution on top (base
	// language "ur"), same composition FormatMoney already proves for fa.
	if got := FormatMoney(12345600, "ur-PK"); got != "₨۱٬۲۳٬۴۵۶٫۰۰" {
		t.Errorf("FormatMoney ur-PK = %q, want Indian grouping + Persian-set digits", got)
	}
	// Every other locale keeps uniform 3-digit grouping — this table
	// change must not leak into unrelated locales.
	if got := FormatMoney(12345600, "en-GB"); got != "₨123,456.00" {
		t.Errorf("FormatMoney en-GB (unaffected control) = %q", got)
	}
	InitCurrency("GBP")
}

// ut-docs#4071: the basket total's data-label is {{ money .Total }} ->
// FormatMoneyDisplay. These literals are the contract the client-side
// e2e (client-money-indian-grouping-4071.spec.ts) asserts
// window.utCurrency.format(100000000) against.
func TestFormatMoneyDisplay_IndianGrouping4071(t *testing.T) {
	InitCurrency("GBP")
	defer InitCurrency("GBP")
	cases := []struct {
		locale string
		minor  int64
		want   string
	}{
		{"en-IN", 100000000, "£10,00,000.00"},
		{"ur-PK", 100000000, "£۱۰٬۰۰٬۰۰۰٫۰۰"},
		{"en-IN", 12345678900, "£12,34,56,789.00"},
		{"ur-PK", 12345678900, "£۱۲٬۳۴٬۵۶٬۷۸۹٫۰۰"},
		{"en", 100000000, "£1,000,000.00"},
	}
	for _, c := range cases {
		if got := FormatMoneyDisplay(c.minor, c.locale); got != c.want {
			t.Errorf("FormatMoneyDisplay(%d, %s) = %q, want %q", c.minor, c.locale, got, c.want)
		}
	}
}

func TestFormatQty_IndianGrouping(t *testing.T) {
	if got := FormatQty(1234567.5, "en-IN"); got != "12,34,567.5" {
		t.Errorf("FormatQty en-IN = %q, want Indian grouping", got)
	}
}

// ut-docs#2819: the server-side twin of MoneyPatternLocal. The item-cost
// and modifier-option handlers used strconv.ParseFloat, which refused a
// German "3,50" and accepted "1e3", "NaN", "Inf" and "0x10". Same grammar
// as the field's pattern, integer arithmetic, no float rounding.
func TestParseMoneyMajor(t *testing.T) {
	ok := []struct {
		raw      string
		decimals int
		want     int64
	}{
		{"3", 2, 300},
		{"3.50", 2, 350},
		{"3,50", 2, 350},
		{"3,5", 2, 350},
		{"0.07", 2, 7},
		{" 12.34 ", 2, 1234},
		{"1000000", 2, 100000000},
		{"350", 0, 350},
		{"1.234", 3, 1234}, // "1,234" is refused as ambiguous (TestThreeDecimalCurrencies_CommaWithThreeDigitsIsRefused)
		{"0", 2, 0},
	}
	for _, c := range ok {
		got, err := ParseMoneyMajor(c.raw, c.decimals)
		if err != nil || got != c.want {
			t.Errorf("ParseMoneyMajor(%q, %d) = %d, %v; want %d", c.raw, c.decimals, got, err, c.want)
		}
	}
	bad := []struct {
		raw      string
		decimals int
	}{
		{"", 2}, {"1e3", 2}, {"0x10", 2}, {"NaN", 2}, {"Inf", 2},
		{"19.999", 2}, {"1,234.56", 2}, {"1.234,56", 2}, {"-3.50", 2},
		{"+3", 2}, {".5", 2}, {"5.", 2}, {"5.5", 0}, {"5,5", 0},
		{"3,50", 0}, {"abc", 2}, {"99999999999999999999", 2},
	}
	for _, c := range bad {
		if got, err := ParseMoneyMajor(c.raw, c.decimals); err == nil {
			t.Errorf("ParseMoneyMajor(%q, %d) = %d, want an error", c.raw, c.decimals, got)
		}
	}
}

// ut-docs#2818: an editable money input's prefill (and its example
// placeholder) uses the shop language's decimal separator, so a German
// till shows "4,00" rather than "4.00". Only the separator changes -- no
// grouping, sign and digits kept -- because the fields that use these are
// MoneyPatternLocal fields whose readers (window.utCurrency.toMinor,
// ParseMoneyMajor) accept either separator but refuse grouping.
func TestLocalizeMajor(t *testing.T) {
	cases := []struct {
		in, locale, want string
	}{
		{"4.00", "de", "4,00"},
		{"4.00", "de-DE", "4,00"},
		{"-0.50", "fr", "-0,50"},
		{"12345.67", "tr", "12345,67"},
		{"1.234", "es", "1,234"},
		{"4.00", "en", "4.00"},
		{"4.00", "fa", "4.00"},
		{"500", "de", "500"},
		{"", "de", ""},
	}
	for _, c := range cases {
		if got := LocalizeMajor(c.in, c.locale); got != c.want {
			t.Errorf("LocalizeMajor(%q, %q) = %q, want %q", c.in, c.locale, got, c.want)
		}
	}
}

func TestMoneyPlaceholderLocalAttr(t *testing.T) {
	cases := []struct {
		decimals int
		example  int64
		locale   string
		want     string
	}{
		{2, 0, "de", `placeholder="0,00"`},
		{2, -50, "de", `placeholder="-50,00"`},
		{2, 0, "en", `placeholder="0.00"`},
		{0, 0, "de", `placeholder="0"`},
	}
	for _, c := range cases {
		if got := string(MoneyPlaceholderLocalAttr(c.decimals, c.example, c.locale)); got != c.want {
			t.Errorf("MoneyPlaceholderLocalAttr(%d, %d, %q) = %s, want %s", c.decimals, c.example, c.locale, got, c.want)
		}
	}
}

// ut-docs#2954: percent fields (promotion, payment fee, tax rates) read the
// same comma-tolerant grammar as money, with two fraction digits, straight
// into basis points -- no strconv.ParseFloat, so "1e3"/"NaN" are refused.
func TestParsePercentBP(t *testing.T) {
	ok := map[string]int64{
		"1,5": 150, "1.5": 150, "19": 1900, "7,25": 725, "0,01": 1,
		"8.5": 850, "100": 10000, "0": 0, " 2,5 ": 250,
	}
	for raw, want := range ok {
		if got, err := ParsePercentBP(raw); err != nil || got != want {
			t.Errorf("ParsePercentBP(%q) = %d, %v; want %d", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "1e3", "NaN", "Inf", "0x10", "-1", "1,555", "1.2.3", "1,2,3", "abc", ",5", "5,"} {
		if got, err := ParsePercentBP(raw); err == nil {
			t.Errorf("ParsePercentBP(%q) = %d, want an error", raw, got)
		}
	}
}

func TestPercentPatternLocalAttr(t *testing.T) {
	want := `pattern="[0-9٠-٩۰-۹]+([.,٫][0-9٠-٩۰-۹]{1,2})?" data-money-local="percent"`
	if got := string(PercentPatternLocalAttr()); got != want {
		t.Fatalf("PercentPatternLocalAttr() = %q, want %q", got, want)
	}
}

// ut-docs#3880: {{ money }} is screen-only, so it is the display variant —
// a negative prefix amount in an RTL locale comes back isolated.
func TestMoneyTemplateFuncUsesDisplayVariant(t *testing.T) {
	InitCurrency("JPY")
	defer InitCurrency("GBP")
	money := FuncsFor("fa")["money"].(func(any) string)
	if got, want := money(int64(-300)), "⁦-¥۳۰۰⁩"; got != want {
		t.Errorf("money(-300) under fa = %q, want %q", got, want)
	}
	if got, want := FuncsFor("en")["money"].(func(any) string)(int64(-300)), "-¥300"; got != want {
		t.Errorf("money(-300) under en = %q, want %q", got, want)
	}
}

// ut-docs#4176: a basis-point rate rendered as a percent follows the
// locale's decimal separator (separator only, Latin digits, like
// LocalizeMajor) -- a de till shows 7,50%, an en till 7.50%.
func TestFormatPercentBP(t *testing.T) {
	cases := []struct {
		bp     int64
		locale string
		want   string
	}{
		{750, "en", "7.50%"},
		{750, "pt", "7,50%"},
		{750, "de", "7,50 %"},
		{750, "de-DE", "7,50 %"},
		{750, "es", "7,50 %"},
		{2000, "fr", "20,00 %"},
		{0, "tr", "%0,00"},
		{750, "tr", "%7,50"},
		{-750, "tr", "-%7,50"},
		{-750, "de", "-7,50 %"},
		{1950, "it", "19,50%"},
		// fa/ar: print path stays Latin digits and ASCII % (ut-docs#4281).
		{750, "fa", "7.50%"},
		{750, "ar", "7.50%"},
	}
	for _, c := range cases {
		if got := FormatPercentBP(c.bp, c.locale); got != c.want {
			t.Errorf("FormatPercentBP(%d, %q) = %q, want %q", c.bp, c.locale, got, c.want)
		}
	}
}

// ut-docs#4281: the print variant must stay pure ASCII for every locale.
func TestFormatPercentBP_PrintIsASCII(t *testing.T) {
	for _, l := range []string{"en", "de", "es", "fr", "pt", "tr", "fa", "ar"} {
		for _, bp := range []int64{750, -750, 0} {
			for _, r := range FormatPercentBP(bp, l) {
				if r > 0x7e {
					t.Errorf("FormatPercentBP(%d, %q) has non-ASCII %U", bp, l, r)
				}
			}
		}
	}
}

func TestFormatPercentBPDisplay(t *testing.T) {
	cases := []struct {
		bp     int64
		locale string
		want   string
	}{
		{750, "en", "7.50%"},
		{750, "pt", "7,50%"},
		{750, "de", "7,50\u00a0%"},
		{750, "es", "7,50\u00a0%"},
		{750, "fr", "7,50\u202f%"},
		{750, "tr", "%7,50"},
		{-750, "tr", "-%7,50"},
		{-750, "de", "-7,50\u00a0%"},
		{750, "fa", "۷٫۵۰٪"},
		{750, "ar", "٧٫٥٠٪"},
	}
	for _, c := range cases {
		if got := FormatPercentBPDisplay(c.bp, c.locale); got != c.want {
			t.Errorf("FormatPercentBPDisplay(%d, %q) = %q, want %q", c.bp, c.locale, got, c.want)
		}
	}
}

func TestFormatPercentDisplay(t *testing.T) {
	cases := []struct {
		plain, locale, want string
	}{
		{"7.5", "en", "7.5%"},
		{"20", "en", "20%"},
		{"7.5", "de", "7,5\u00a0%"},
		{"20", "fr", "20\u202f%"},
		{"7.5", "tr", "%7,5"},
		{"-3", "tr", "-%3"},
		{"-3", "de", "-3\u00a0%"},
		{"7.5", "fa", "۷٫۵٪"},
		{"20", "ar", "٢٠٪"},
	}
	for _, c := range cases {
		if got := FormatPercentDisplay(c.plain, c.locale); got != c.want {
			t.Errorf("FormatPercentDisplay(%q, %q) = %q, want %q", c.plain, c.locale, got, c.want)
		}
	}
}

// ut-docs#4176: {{ bpPercent }} in a request-scoped template (sale-screen
// discount label, receipt) is bound to the request locale.
func TestFuncsForBPPercentIsLocaleBound(t *testing.T) {
	for locale, want := range map[string]string{"en": "7.50%", "de": "7,50\u00a0%"} {
		fn, ok := FuncsFor(locale)["bpPercent"].(func(int64) string)
		if !ok {
			t.Fatalf("FuncsFor(%q)[bpPercent] has the wrong type", locale)
		}
		if got := fn(750); got != want {
			t.Errorf("FuncsFor(%q) bpPercent(750) = %q, want %q", locale, got, want)
		}
	}
}

// An amount that carries its own currency code is formatted by that code's
// ISO 4217 minor unit, whether or not the Settings picker offers it
// (ut-docs#4768 review D1: a KWD channel order showed 125.00).
func TestFormatMoneyIn_UsesTheCodesMinorUnit(t *testing.T) {
	for _, c := range []struct {
		minor      int64
		code, want string
	}{
		{1200, "JPY", "¥1,200"},
		{12500, "KWD", "KWD 12.500"},
		{1250, "BHD", "BHD 1.250"},
		{1200, "KRW", "KRW 1,200"},
		{12345, "EUR", "€123.45"},
		{12345, "CHF", "CHF 123.45"},
	} {
		if got := FormatMoneyIn(c.minor, c.code, "en"); got != c.want {
			t.Errorf("FormatMoneyIn(%d, %s) = %q, want %q", c.minor, c.code, got, c.want)
		}
	}
}

// {{ moneyIn amount code }} is the template form.
func TestMoneyInTemplateFunc(t *testing.T) {
	f := FuncsFor("en")["moneyIn"].(func(any, string) string)
	if got := f(int64(12500), "KWD"); got != "KWD 12.500" {
		t.Errorf("moneyIn = %q", got)
	}
	if got := f(moneypkg.FromMinor(1200), "JPY"); got != "¥1,200" {
		t.Errorf("moneyIn money = %q", got)
	}
}
