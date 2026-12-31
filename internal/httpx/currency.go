package httpx

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/numtext"
	"github.com/universaltill/universal-till/internal/print"
)

// CurrencyInfo describes how a currency is written. Display is a symbol (£)
// or a word (ریال); Suffix places it after the number in logical order —
// which is visually to the LEFT of the digits in RTL text, matching how
// rial/toman prices are written. Decimals is the minor-unit exponent:
// GBP = 2 (100 pence per pound), IRR/IRT = 0 (rial and toman have no
// working subunit — 1 toman = 10 rials, and neither divides by 100).
type CurrencyInfo struct {
	Code     string
	Name     string // picker label
	Display  string // symbol or word
	Suffix   bool   // display always goes after the number (logical order); when false the language decides (moneyPlacement)
	Decimals int    // minor units per major = 10^Decimals
	// PreferCode marks a currency whose symbol is a script-specific glyph
	// (Arabic-script), so display mode "auto"
	// (the default) writes the ISO code instead ("AED 12.50"). The
	// registry is the single source of truth: no call site or template
	// special-cases a currency (ut-docs#5410).
	PreferCode bool
	// PlaceFixed marks a position the shop chose itself (its own symbol):
	// Suffix is then the answer in every language.
	PlaceFixed bool
	// Denominations lists the currency's real circulating physical
	// banknotes and coins, in minor units, strictly descending (largest
	// first — the order the shift-close cash-count grid renders in,
	// ut-docs#1291). Unlike Decimals/Display this has no algorithmic
	// derivation — different currencies have entirely different physical
	// denominations, not just a different symbol or decimal count — so
	// every registry entry lists its own.
	Denominations []int64
	// Curated marks an entry with its own symbol and placement; the pickers
	// list these first, under their own group.
	Curated bool
	// Countries is ISO 4217's country and entity names for the code, joined
	// with "; " and in ISO's own upper case: what the picker's search reads,
	// so "Rwanda" finds RWF. Empty for a code ISO does not carry.
	Countries string
}

// currencies.json is the till's currency table: DATA, not code. It holds the
// curated entries first (own symbol, placement and, where verified, the
// circulating notes and coins), then every other code of ISO 4217 "List one:
// Current currency & funds" as published by SIX, the ISO 4217 maintenance
// agency (Pblshd 2026-09-17, downloaded 2026-12-25 from
// https://www.six-group.com/dam/download/financial-information/data-center/iso-currrency/lists/list-one.xml;
// the same file is testdata/iso4217-list-one.xml, and
// TestCurrencyData_HoldsEveryActiveISOCode holds the two together).
//
// A generic entry has ISO's English name and exponent and no symbol: it is
// written as the ISO code before the number ("KES 1,500.00"). An entry with
// not_offered stays in the table (an amount that arrives in that currency
// still formats with the right exponent) but no picker offers it: funds,
// metals and units of account. The offered currencies have 0, 2 or 3 decimals
// (three: BHD, JOD, KWD, LYD, OMR, TND).
//
// An embedded file rather than a database table: the list is the same for
// every shop, changes only when ISO amends it, and a new till build is how a
// till learns anything new, so a table would be a second copy to migrate,
// replicate and back up with nothing shop-specific in it.
//
//go:embed currencies.json
var currenciesJSON []byte

// currencyRecord is one row of currencies.json.
type currencyRecord struct {
	Code          string  `json:"code"`
	Name          string  `json:"name"`
	Symbol        string  `json:"symbol"`
	Suffix        bool    `json:"suffix"`
	PreferCode    bool    `json:"prefer_code"`
	Decimals      int     `json:"decimals"`
	ISODecimals   *int    `json:"iso_decimals"` // ISO's exponent where Decimals deliberately differs
	NonISO        bool    `json:"non_iso"`
	Curated       bool    `json:"curated"`
	NotOffered    string  `json:"not_offered"` // reason; empty = offered
	Note          string  `json:"note"`
	Denominations []int64 `json:"denominations"`
	// Countries is ISO's country and entity names for the code.
	Countries []string `json:"countries"`
	// LegacyDecimals is the decimals a till build from before this file
	// wrote the code with, where that differs from Decimals: such a build
	// accepted any text as the currency and wrote an unknown code with two
	// decimals. A till that already sold that way keeps it
	// (InitCurrencyDecimalsInForce).
	LegacyDecimals *int `json:"legacy_decimals"`
}

// The registry the pickers offer, and every row by code. Minor units in the
// database are the smallest unit of the SELECTED currency: pence for GBP,
// whole rials for IRR, whole francs for RWF -- switching currency does not
// convert amounts.
var currencyRegistry, currencyRecords = mustLoadCurrencies(currenciesJSON)

func mustLoadCurrencies(raw []byte) ([]CurrencyInfo, map[string]currencyRecord) {
	var rows []currencyRecord
	// A key the loader does not know is refused, not dropped: a misspelt
	// "decimals" would otherwise load as 0.
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rows); err != nil {
		panic("httpx: currencies.json: " + err.Error())
	}
	offered := make([]CurrencyInfo, 0, len(rows))
	byCode := make(map[string]currencyRecord, len(rows))
	for _, r := range rows {
		if len(r.Code) != 3 || r.Code != strings.ToUpper(r.Code) || r.Name == "" || r.Decimals < 0 {
			panic("httpx: currencies.json: bad row " + r.Code)
		}
		if _, dup := byCode[r.Code]; dup {
			panic("httpx: currencies.json: duplicate code " + r.Code)
		}
		if r.LegacyDecimals != nil && (*r.LegacyDecimals < 0 || *r.LegacyDecimals > 2) {
			panic("httpx: currencies.json: bad legacy_decimals on " + r.Code)
		}
		byCode[r.Code] = r
		if r.NotOffered != "" {
			continue
		}
		// Only 0, 2 and 3 decimals are checked end to end on the till.
		if r.Decimals != 0 && r.Decimals != 2 && r.Decimals != 3 {
			panic("httpx: currencies.json: " + r.Code + " is offered with decimals the till has not been checked with")
		}
		c := CurrencyInfo{Code: r.Code, Name: r.Name, Display: r.Symbol, Suffix: r.Suffix,
			Decimals: r.Decimals, PreferCode: r.PreferCode, Denominations: r.Denominations, Curated: r.Curated,
			Countries: strings.Join(r.Countries, "; ")}
		if c.Display == "" {
			// No invented symbols: a generic entry is written with its code.
			c.Display, c.Suffix = r.Code, false
		}
		offered = append(offered, c)
	}
	return offered, byCode
}

// currencyRecordByCode returns the data-file row for an exact upper-case
// code, offered or not.
func currencyRecordByCode(code string) (currencyRecord, bool) {
	r, ok := currencyRecords[code]
	return r, ok
}

// Currencies returns the currencies the Settings and setup pickers offer:
// the curated entries first, then the rest of ISO 4217 by name.
func Currencies() []CurrencyInfo { return currencyRegistry }

// CurrenciesCommon and CurrenciesOther split Currencies for a picker's two
// groups: the curated entries, then the rest of ISO 4217.
func CurrenciesCommon() []CurrencyInfo { return currenciesWhere(true) }
func CurrenciesOther() []CurrencyInfo  { return currenciesWhere(false) }

func currenciesWhere(curated bool) []CurrencyInfo {
	var out []CurrencyInfo
	for _, c := range currencyRegistry {
		if c.Curated == curated {
			out = append(out, c)
		}
	}
	return out
}

// CurrencyByCode resolves a code; unknown codes fall back to "CODE 1.23".
// This fallback makes CurrencyByCode unsuitable as a validity check on its
// own (ut-docs#970 review, finding F1) — CurrencyByCode(v).Code == v is
// ALWAYS true for an already-uppercased/trimmed v, known or not, so that
// idiom silently accepts anything. Callers that need to reject an unknown
// code must use IsKnownCurrency instead.
func CurrencyByCode(code string) CurrencyInfo {
	code = strings.ToUpper(strings.TrimSpace(code))
	for _, c := range currencyRegistry {
		if c.Code == code {
			if n, legacy := decimalsInForce(code); legacy && n != c.Decimals {
				// This till sold under the code before the data file knew
				// it: it keeps the decimals and the code prefix it had.
				return CurrencyInfo{Code: code, Name: code, Display: code + " ", Decimals: n}
			}
			return c
		}
	}
	return CurrencyInfo{Code: code, Name: code, Display: code + " ", Decimals: 2}
}

// currencyDecimalsOverride is the till's stored decision for its own
// currency (store.currency_decimals_in_force), published at start and on
// every currency save.
type currencyDecimalsOverride struct {
	code     string
	decimals int
}

var currencyInForce atomic.Value // currencyDecimalsOverride

// InitCurrencyDecimalsInForce publishes the decimals this till uses for
// code. They differ from the data file's only on a till that already had
// sales under a code which earlier builds wrote with two decimals: showing
// such a till's stored amounts with the file's decimals would change every
// one of them a hundredfold. An empty code clears it.
func InitCurrencyDecimalsInForce(code string, decimals int) {
	currencyInForce.Store(currencyDecimalsOverride{code: strings.ToUpper(strings.TrimSpace(code)), decimals: decimals})
}

func decimalsInForce(code string) (int, bool) {
	o, ok := currencyInForce.Load().(currencyDecimalsOverride)
	if !ok || o.code == "" || o.code != code {
		return 0, false
	}
	return o.decimals, true
}

// CurrencyDecimalsOnFile is the data file's decimals for an offered code,
// whatever this till's stored decision says; 2 for any other code.
func CurrencyDecimalsOnFile(code string) int {
	r, ok := currencyRecordByCode(strings.ToUpper(strings.TrimSpace(code)))
	if !ok || r.NotOffered != "" {
		return 2
	}
	return r.Decimals
}

// LegacyCurrencyDecimals is the decimals a till build from before the data
// file wrote code with; differs is false when that is what the file says
// too (every code those builds knew, every two-decimal code, and a code the
// pickers do not offer).
func LegacyCurrencyDecimals(code string) (decimals int, differs bool) {
	r, ok := currencyRecordByCode(strings.ToUpper(strings.TrimSpace(code)))
	if !ok || r.NotOffered != "" || r.LegacyDecimals == nil || *r.LegacyDecimals == r.Decimals {
		return 0, false
	}
	return *r.LegacyDecimals, true
}

// isoMinorUnits is the ISO 4217 minor-unit exponent of a code the pickers
// do not offer, for an amount that arrives with its own currency (a channel
// order, a plugin cell): read from the data file, 2 for a code it does not
// hold.
func isoMinorUnits(code string) int {
	if r, ok := currencyRecordByCode(code); ok {
		if r.ISODecimals != nil {
			return *r.ISODecimals
		}
		return r.Decimals
	}
	return 2
}

// IsKnownCurrency reports whether code is a currency the pickers offer (a
// row of currencies.json without not_offered) — unlike
// CurrencyByCode, this genuinely rejects an unrecognised code instead of
// silently fabricating a plausible-looking CurrencyInfo for it.
func IsKnownCurrency(code string) bool {
	code = strings.ToUpper(strings.TrimSpace(code))
	for _, c := range currencyRegistry {
		if c.Code == code {
			return true
		}
	}
	return false
}

// ActiveCurrency returns the configured currency's formatting info.
func ActiveCurrency() CurrencyInfo {
	code := "GBP"
	if v := currencyCode.Load(); v != nil {
		if s, ok := v.(string); ok && s != "" {
			code = s
		}
	}
	return CurrencyByCode(code).withOwnSymbol(CurrencyDisplayMode())
}

// withOwnSymbol is resolveDisplay with the shop's own symbol for c's
// currency, when it has one (store.currency_own_symbol): the shop's text and
// position replace the registry's under every display mode but "code".
func (c CurrencyInfo) withOwnSymbol(mode string) CurrencyInfo {
	if mode != CurrencyDisplayCode {
		if o, _ := currencyOwnSymbol.Load().(ownCurrencySymbol); o.code != "" && o.code == c.Code {
			c.Display, c.Suffix, c.PreferCode = o.text, o.after, false
			c.PlaceFixed = true // the shop chose the position, the language does not move it
			return c
		}
	}
	return c.resolveDisplay(mode)
}

// ownCurrencySymbol is the published store.currency_own_symbol.
type ownCurrencySymbol struct {
	code, text string
	after      bool
}

// currencyOwnSymbol holds an ownCurrencySymbol (zero value: none).
var currencyOwnSymbol atomic.Value

// Own-symbol positions as stored in the record.
const (
	CurrencySymbolBefore = "before"
	CurrencySymbolAfter  = "after"
	// currencyOwnSymbolMaxRunes bounds the shop's text: long enough for a
	// word such as "ریال" or "FRw", short enough for a receipt column.
	currencyOwnSymbolMaxRunes = 8
)

// ownSymbolDigitLookalikes are letters that read as a digit or a stroke
// when they stand alone: l I O o, the same shapes in Greek and Cyrillic, the
// dental click and the Arabic alef. A symbol made only of these (with or
// without '.' and '/') is refused; inside a word ("lei", "ریال") they are
// fine. The list is the common cases, not every confusable in Unicode.
var ownSymbolDigitLookalikes = map[rune]bool{
	'l': true, 'I': true, 'O': true, 'o': true,
	'\u039F': true, '\u03BF': true, '\u0399': true, // Greek Ο ο Ι
	'\u041E': true, '\u043E': true, '\u0406': true, '\u04C0': true, '\u04CF': true, // Cyrillic О о І Ӏ ӏ
	'\u01C0': true, // ǀ
	'\u0627': true, // Arabic alef
}

// validOwnSymbolText reports whether s can be written as a currency symbol:
// 1 to 8 runes, each a letter, a combining mark, a currency sign, '.' or
// '/', and at least one of them a currency sign or a letter that cannot be
// taken for a digit (ownSymbolDigitLookalikes). Refused: a digit (it would
// read as part of the amount), a space, markup, control and bidi-control
// characters; '.' or '/' alone; a combining mark without a letter before
// it; modifier letters (category Lm) and the Lisu tone letters
// U+A4F8..U+A4FD, which are letters to Unicode but look like '.', ',', ':'
// and an apostrophe.
func validOwnSymbolText(s string) bool {
	n, strong, afterLetter := 0, false, false
	for _, r := range s {
		n++
		switch {
		case (r >= 0xA4F8 && r <= 0xA4FD) || unicode.Is(unicode.Lm, r):
			return false
		case unicode.Is(unicode.Sc, r):
			strong, afterLetter = true, false
		case unicode.IsLetter(r):
			if !ownSymbolDigitLookalikes[r] {
				strong = true
			}
			afterLetter = true
		case unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Mc, r):
			if !afterLetter {
				return false
			}
		case r == '.' || r == '/':
			afterLetter = false
		default:
			return false
		}
	}
	return n >= 1 && n <= currencyOwnSymbolMaxRunes && strong
}

// CurrencyOwnSymbolRecord builds the stored record for a shop's own symbol
// of currency code: "CODE:before:TEXT" or "CODE:after:TEXT". The code is in
// the record so the text never applies to another currency. An error means
// the text or the code cannot be stored.
func CurrencyOwnSymbolRecord(code, text string, after bool) (string, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	text = strings.TrimSpace(text)
	if !isCurrencyCodeShape(code) {
		return "", fmt.Errorf("currency own symbol: bad currency code %q", code)
	}
	if !validOwnSymbolText(text) {
		return "", fmt.Errorf("currency own symbol: %q cannot be a currency symbol", text)
	}
	pos := CurrencySymbolBefore
	if after {
		pos = CurrencySymbolAfter
	}
	return code + ":" + pos + ":" + text, nil
}

// ParseCurrencyOwnSymbol reads a stored record; ok is false for an empty or
// malformed one.
func ParseCurrencyOwnSymbol(record string) (code, text string, after, ok bool) {
	parts := strings.SplitN(record, ":", 3)
	if len(parts) != 3 || !isCurrencyCodeShape(parts[0]) || !validOwnSymbolText(parts[2]) {
		return "", "", false, false
	}
	switch parts[1] {
	case CurrencySymbolBefore:
	case CurrencySymbolAfter:
		after = true
	default:
		return "", "", false, false
	}
	return parts[0], parts[2], after, true
}

func isCurrencyCodeShape(code string) bool {
	if len(code) != 3 {
		return false
	}
	for i := 0; i < 3; i++ {
		if code[i] < 'A' || code[i] > 'Z' {
			return false
		}
	}
	return true
}

// InitCurrencyOwnSymbol publishes the shop's own symbol record; an empty or
// malformed record publishes none.
func InitCurrencyOwnSymbol(record string) {
	code, text, after, ok := ParseCurrencyOwnSymbol(record)
	if !ok {
		currencyOwnSymbol.Store(ownCurrencySymbol{})
		return
	}
	currencyOwnSymbol.Store(ownCurrencySymbol{code: code, text: text, after: after})
}

// Currency display modes (store.currency_display, ut-docs#5410).
const (
	CurrencyDisplayAuto   = "auto"   // registry decides per currency (PreferCode)
	CurrencyDisplaySymbol = "symbol" // always the registry symbol
	CurrencyDisplayCode   = "code"   // always the ISO code
)

// IsCurrencyDisplayMode reports whether v is a storable display mode.
func IsCurrencyDisplayMode(v string) bool {
	switch v {
	case CurrencyDisplayAuto, CurrencyDisplaySymbol, CurrencyDisplayCode:
		return true
	}
	return false
}

// resolveDisplay returns c as it is written under mode: the code form is a
// prefix with one space ("AED 12.50"), the symbol form is the registry's.
// An unknown or empty mode is auto.
func (c CurrencyInfo) resolveDisplay(mode string) CurrencyInfo {
	if mode == CurrencyDisplaySymbol {
		return c
	}
	if mode == CurrencyDisplayCode || c.PreferCode {
		c.Display = c.Code
		c.Suffix = false
	}
	return c
}

// FormatMoneyWith is the pure form of FormatMoney: c, locale, digit shape
// and display mode are arguments, nothing is read from process state.
func FormatMoneyWith(minor int64, c CurrencyInfo, locale string, digitShape bool, mode string) string {
	return formatMoneyCurrency(minor, c.resolveDisplay(mode), locale, digitShape)
}

func hasArabicScript(s string) bool {
	for _, r := range s {
		if (r >= 0x0600 && r <= 0x077F) || (r >= 0xFB50 && r <= 0xFEFF) {
			return true
		}
	}
	return false
}

// FormatMoneyPrint renders minor units for a thermal printer: Latin digits,
// the shop's display mode, no bidi controls, and the ISO code in place of a
// symbol the printer's charset cannot print (an Arabic dirham sign on cp858
// would otherwise print as '?'). Receipts, EOD reports and labels use it
// instead of the old Latin-digit variant.
func FormatMoneyPrint(minor int64, locale, charset string) string {
	c := ActiveCurrency()
	if !print.Encodable(c.Display, charset) || hasArabicScript(c.Display) {
		// hasArabicScript: print.Encodable treats utf8 (the default charset
		// for AED/SAR/IQD shops) as pass-through, but a thermal head has no
		// Arabic glyphs, so the symbol would print as mojibake (review).
		c.Display = c.Code
		if !c.PlaceFixed { // the shop's own position holds for the code too
			c.Suffix = false
		}
	}
	return formatMoneyOnPaper(minor, c, locale, false)
}

// FormatMoneyPaper is FormatMoney laid out for paper (formatMoneyOnPaper),
// with the locale's digits and the shop's sign as they are: the printed
// invoice.
func FormatMoneyPaper(minor int64, locale string) string {
	return formatMoneyOnPaper(minor, ActiveCurrency(), locale, true)
}

func formatMoneyOnPaper(minor int64, c CurrencyInfo, locale string, digitShape bool) string {
	if IsRTL(locale) {
		// Paper is drawn left to right without bidi, so a sign after the
		// number in reading order is a sign on its left here.
		c.PlaceFixed = true
	}
	// A plain space: not every printer's code page has the no-break one.
	return strings.ReplaceAll(formatMoneyCurrency(minor, c, locale, digitShape), "\u00a0", " ")
}

// Digit sets for locales that write numbers in their own numerals.
var (
	digitsFa = [10]rune{'۰', '۱', '۲', '۳', '۴', '۵', '۶', '۷', '۸', '۹'} // Extended Arabic-Indic
	digitsAr = [10]rune{'٠', '١', '٢', '٣', '٤', '٥', '٦', '٧', '٨', '٩'} // Arabic-Indic
)

// localeDigits returns the digit set for a locale, or nil for Latin digits.
func localeDigits(locale string) *[10]rune {
	lang := strings.ToLower(locale)
	if i := strings.IndexAny(lang, "-_"); i > 0 {
		lang = lang[:i]
	}
	switch lang {
	case "fa", "ur", "ps":
		return &digitsFa
	case "ar":
		return &digitsAr
	}
	return nil
}

// LocalizeDigits rewrites ASCII digits (and separators) into the locale's
// numerals — "12,345.60" → "۱۲٬۳۴۵٫۶۰" for fa. Latin locales pass through.
func LocalizeDigits(s, locale string) string {
	set := localeDigits(locale)
	if set == nil {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(set[r-'0'])
		case r == ',':
			b.WriteRune('٬') // Arabic thousands separator
		case r == '.':
			b.WriteRune('٫') // Arabic decimal separator
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// groupThousands inserts sep into an unsigned integer string every 3 digits.
func groupThousands(s string, sep byte) string {
	n := len(s)
	if n <= 3 {
		return s
	}
	var b strings.Builder
	head := n % 3
	if head > 0 {
		b.WriteString(s[:head])
	}
	for i := head; i < n; i += 3 {
		if b.Len() > 0 {
			b.WriteByte(sep)
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

// indianGrouping reports whether locale uses the Indian numbering
// convention — the last 3 digits as one group, then every 2 digits
// leftward ("123456789" -> "12,34,56,789") — instead of groupThousands'
// uniform 3-digit grouping (ut-docs#1632). en-IN/ur-PK are this product's
// only locales that need it (internal/data.BuiltinCountryDefaults'
// IN->en-IN, PK->ur-PK); checked as a full lowercased tag, same style as
// dateLayout's "en-us" special case, since this is a REGION distinction
// within "en", not a base-language one.
func indianGrouping(locale string) bool {
	lang := strings.ToLower(locale)
	return lang == "en-in" || lang == "ur-pk"
}

// groupIndianStyle inserts sep into an unsigned integer string using the
// Indian numbering convention: the last 3 digits form one group, then
// every 2 digits leftward ("123456789" -> "12,34,56,789",
// "123456" -> "1,23,456").
func groupIndianStyle(s string, sep byte) string {
	n := len(s)
	if n <= 3 {
		return s
	}
	rest, last3 := s[:n-3], s[n-3:]
	var b strings.Builder
	head := len(rest) % 2
	if head > 0 {
		b.WriteString(rest[:head])
	}
	for i := head; i < len(rest); i += 2 {
		if b.Len() > 0 {
			b.WriteByte(sep)
		}
		b.WriteString(rest[i : i+2])
	}
	if b.Len() > 0 {
		b.WriteByte(sep)
	}
	b.WriteString(last3)
	return b.String()
}

// formatGrouped re-renders a plain decimal string v (Go's usual "-1234.56"
// shape, one optional leading '-', one optional '.') using locale's
// grouping/decimal-separator convention — shared by the FormatMoney* and
// FormatQty* families below.
func formatGrouped(v, locale string) string {
	neg := strings.HasPrefix(v, "-")
	if neg {
		v = v[1:]
	}
	thousands, decimal := numberSeparators(locale)
	intPart, fracPart, hasFrac := strings.Cut(v, ".")
	var out string
	if indianGrouping(locale) {
		out = groupIndianStyle(intPart, thousands)
	} else {
		out = groupThousands(intPart, thousands)
	}
	if hasFrac {
		out += string(decimal) + fracPart
	}
	if neg {
		out = "-" + out
	}
	return out
}

// FormatMoney renders minor units in the active currency for a locale:
// decimals, symbol-vs-word placement, thousands grouping/decimal
// convention, and localized digits all follow the currency + locale
// ("£1.23", "1.234,56 €" for de-DE, "12,345 ریال" → rendered as
// "۱۲٬۳۴۵ ریال" under a fa locale).
func FormatMoney(minor int64, locale string) string {
	return formatMoney(minor, locale, true)
}

// FormatMoneyDisplay is FormatMoney for on-screen HTML text: in an RTL
// locale a negative amount whose symbol leads ("-¥۳۰۰", "-KWD ۰٫۵۰") is
// wrapped in a left-to-right isolate (U+2066 ... U+2069) so it displays as
// one unit with the sign left of the symbol for every currency
// (ut-docs#3880) -- CLDR's fa format does the same with an LRM. Unwrapped,
// the bidi algorithm gives "-" and a symbol like "¥" the paragraph's RTL
// direction, so "-¥۳۰۰" showed as "۳۰۰¥-" while "-KWD ..." kept another
// order. A suffix amount ("-۱۲٬۳۴۵ ریال") already reads sign-first right to
// left with the word where a positive amount has it, so it is left alone;
// a Latin code or symbol that follows gets a right-to-left isolate (rtlIsolate).
// Screen only: print paths (the ESC/POS raster has no bidi handling) keep
// FormatMoney / FormatMoneyPrint, which never emit bidi controls.
func FormatMoneyDisplay(minor int64, locale string) string {
	s := FormatMoney(minor, locale)
	// ActiveCurrency is already resolved against the display mode, so a
	// code is isolated like any other sign.
	return rtlIsolate(s, minor, ActiveCurrency(), locale)
}

func formatMoney(minor int64, locale string, digitShape bool) string {
	return formatMoneyCurrency(minor, ActiveCurrency(), locale, digitShape)
}

// FormatMoneyIn is FormatMoney in a named currency rather than the active
// one -- for an amount that carries its own ISO-4217 code (a plugin view's
// money cell, ADR-0121 §7, ut-docs#3160). An unknown code renders as
// "CODE 1.23" (CurrencyByCode's fallback).
func FormatMoneyIn(minor int64, code, locale string) string {
	c := CurrencyByCode(code)
	if _, legacy := decimalsInForce(c.Code); !IsKnownCurrency(code) || legacy {
		// Not offered by the pickers: the ISO 4217 exponent, so a KWD amount
		// is 12.500, not 125.00 (ut-docs#4768). CurrencyByCode keeps its
		// two-decimal fallback for the active-currency paths. The same holds
		// on a till that keeps its earlier decimals for its own currency: an
		// amount that arrives with its own code is in ISO's units.
		c.Decimals = isoMinorUnits(c.Code)
	}
	return formatMoneyCurrency(minor, c.withOwnSymbol(CurrencyDisplayMode()), locale, true)
}

// FormatMoneyCode renders an amount this till wrote (a payment, a price) for an
// English text that is read far from the till's screen: the Problems list, the
// log, an answer to the cloud ("EUR 12.00", "JPY 1,200", "BHD 12.500"). Always
// the ISO code and Latin digits, whatever the display settings. The decimals are
// the ones the till writes the currency with, so a till that keeps an earlier
// build's two decimals for BHD reads its own amounts right; FormatMoneyIn is for
// amounts that arrive in ISO's units. An empty code is the till's own currency.
func FormatMoneyCode(minor int64, code string) string {
	if strings.TrimSpace(code) == "" {
		code = ActiveCurrency().Code
	}
	return formatMoneyCurrency(minor, CurrencyByCode(code).resolveDisplay(CurrencyDisplayCode), "en", false)
}

// FormatMoneyInDisplay is FormatMoneyIn for on-screen HTML: the same RTL
// left-to-right isolate FormatMoneyDisplay applies, for a code-prefixed or
// negative prefix amount in a named currency ("USD ١٢٫٥٠" on an ar till).
func FormatMoneyInDisplay(minor int64, code, locale string) string {
	s := FormatMoneyIn(minor, code, locale)
	c := CurrencyByCode(code).withOwnSymbol(CurrencyDisplayMode())
	return rtlIsolate(s, minor, c, locale)
}

// rtlIsolate keeps the order of s, an amount of minor in c, on a right-to-left
// page.
//
// A sign after the number ("١٢٫٥٠ AED" in Arabic) gets a right-to-left isolate
// (U+2067): bare, or with only a U+200F in front, the sign and the minus
// change sides between the page, a <bdi> and dir="ltr" (measured in Chrome,
// ut-docs#8976). A word in Arabic script has its own direction and stays bare.
//
// A code or word before the number ("AED ١٢٫٥٠"), and any negative amount with
// the sign before it, gets a left-to-right one (U+2066); a positive amount
// after a one-character symbol already reads correctly (ut-docs#5410).
func rtlIsolate(s string, minor int64, c CurrencyInfo, locale string) string {
	if !IsRTL(locale) {
		return s
	}
	after, _ := moneyPlacement(c, locale)
	switch {
	case after && !hasArabicScript(c.Display):
		return "\u2067" + s + "\u2069"
	case !after && (minor < 0 || utf8.RuneCountInString(strings.TrimSpace(c.Display)) > 1):
		return "\u2066" + s + "\u2069"
	}
	return s
}

// FormatDecimal renders a plain decimal string ("-1234.5", digits with one
// optional leading '-' and one optional '.') with locale's grouping,
// decimal separator and digit shape -- no float round-trip. A plugin view's
// number cell (ut-docs#3160); the caller validates the grammar.
func FormatDecimal(plain, locale string) string {
	return LocalizeDigits(formatGrouped(plain, locale), locale)
}

func formatMoneyCurrency(minor int64, c CurrencyInfo, locale string, digitShape bool) string {
	neg := minor < 0
	if neg {
		minor = -minor
	}
	var num string
	if c.Decimals <= 0 {
		num = fmt.Sprintf("%d", minor)
	} else {
		pow := int64(1)
		for i := 0; i < c.Decimals; i++ {
			pow *= 10
		}
		num = fmt.Sprintf("%d.%0*d", minor/pow, c.Decimals, minor%pow)
	}
	num = formatGrouped(num, locale)
	if digitShape {
		num = LocalizeDigits(num, locale)
	}
	// The language places the currency sign (money_placement.go, ut-docs#8976).
	sign := strings.TrimSpace(c.Display)
	after, gap := moneyPlacement(c, locale)
	out := sign + gap + num
	if after {
		out = num + gap + sign
	}
	// ut-docs#3880: the sign leads the whole amount, symbol included
	// ("-£42.50", "-¥300", "-42,50 €"), as CLDR formats a negative currency
	// in every locale this product ships -- never "£-42.50".
	if neg {
		out = "-" + out
	}
	return out
}

// FormatQty renders a sale-line quantity following locale's grouping/
// decimal convention (ut-docs#1130) — "1.5" renders "1,5" under a de-DE
// locale, matching FormatMoney's decimal-separator swap, and digit shape
// follows locale the same way too ("1.5" → "۱٫۵" under fa).
//
// Wired into the template FuncMap as {{ qty }} (ut-docs#2221) for every
// on-screen, non-editable quantity display: receipt.html, invoice.html,
// order_view.html, journal_detail.html, self_order_cart.html, Open
// orders' pay-at-the-counter tab, and the reports tabs (top/slow items,
// dead stock, by-department, and the archived-EOD list's counts and
// by-article-group/by-article/by-order-type breakdowns, ut-docs#5784) — the quantity-side twin of
// FormatMoney's own {{ money }} binding. Two things stay Latin-only
// deliberately, via FormatQtyLatin below, not this: any ESC/POS print path
// (a thermal printer can't render Arabic-Indic glyphs), and basket.html's
// qty-input, an editable field whose value is read back and validated
// server-side against a plain-ASCII-digit pattern.
func FormatQty(qty float64, locale string) string {
	return LocalizeDigits(formatGrouped(strconv.FormatFloat(qty, 'f', -1, 64), locale), locale)
}

// FormatQtyLatin is FormatQty without digit-shape substitution — for
// ESC/POS receipt/kitchen-ticket printing, same reasoning as
// FormatMoneyPrint.
func FormatQtyLatin(qty float64, locale string) string {
	return formatGrouped(strconv.FormatFloat(qty, 'f', -1, 64), locale)
}

// FormatMajorPlain renders minor units as a plain decimal major-unit string
// — no symbol, no thousands grouping, no locale digit substitution — for
// prefilling an editable decimal-mode input that window.utCurrency.toMinor()
// (or an equivalent Go-side parse) will convert back to minor units.
// decimals-aware unlike a hardcoded `/100`: a 0-decimal currency's minor
// units ARE its major units (500 IRT stays "500", never "5.00").
// ut-docs#1274: CarryForwardDisplay used to hardcode `%d.%02d` against
// `/100`, silently wrong on any 0-decimal shop (IRR/IRT/IQD/AFN/JPY).
func FormatMajorPlain(minor int64, decimals int) string {
	neg := minor < 0
	if neg {
		minor = -minor
	}
	var s string
	if decimals <= 0 {
		s = fmt.Sprintf("%d", minor)
	} else {
		pow := int64(1)
		for i := 0; i < decimals; i++ {
			pow *= 10
		}
		s = fmt.Sprintf("%d.%0*d", minor/pow, decimals, minor%pow)
	}
	if neg {
		s = "-" + s
	}
	return s
}

// MoneyPattern renders the value a decimal-mode money input's `pattern`
// attribute should hold at the given currency's decimals: integer-only for
// a 0-decimal currency, otherwise up to `decimals` fractional digits.
// Generic over decimals rather than hardcoded to 2 -- the registry only
// holds 0- and 2-decimal currencies today, but a hardcoded `{1,2}` would
// silently reject valid input the day a 3-decimal currency (KWD/BHD/OMR)
// is added, the same class of bug this whole card (ut-docs#1274) fixes for
// `/100`. Plain string, for use from Go and from tests -- template callers
// use MoneyPatternAttr instead (see its doc comment for why).
func MoneyPattern(decimals int) string {
	if decimals <= 0 {
		return `[0-9]+`
	}
	return fmt.Sprintf(`[0-9]+(\.[0-9]{1,%d})?`, decimals)
}

// MoneyPlaceholder renders an example major-unit amount at the given
// currency's decimals: MoneyPlaceholder(2, 50) -> "50.00",
// MoneyPlaceholder(0, 50) -> "50", MoneyPlaceholder(3, 50) -> "50.000".
// example may be negative (an adjustment/payout field's example, e.g.
// -50 -> "-50.00"). Plain string, for use from Go and from tests --
// template callers use MoneyPlaceholderAttr instead.
func MoneyPlaceholder(decimals int, example int64) string {
	if decimals <= 0 {
		return fmt.Sprintf("%d", example)
	}
	return fmt.Sprintf("%d.%s", example, strings.Repeat("0", decimals))
}

// MoneyPatternAttr renders the WHOLE `pattern="…"` HTML attribute (not
// just its value) for a decimal-mode money input -- see MoneyPattern for
// the regex shape. signed prepends `-?` for a field that allows a leading
// minus (e.g. a payout/adjustment).
//
// Returns template.HTMLAttr, not string: the regex contains a literal '+',
// and html/template's contextual auto-escaper HTML-entity-encodes it to
// "&#43;" whenever a plain string/template.HTML value is substituted
// INSIDE an already hand-quoted `pattern="{{ ... }}"` -- harmless to a
// real browser (attribute values are entity-decoded before use, so the
// pattern still validates correctly) but it breaks a literal-`+` substring
// check and departs from how this same pattern reads everywhere else it's
// still hand-typed directly into markup (e.g. index.html's #pfand-amount).
// template.HTMLAttr only suppresses that escaping when the ACTION PRODUCES
// THE WHOLE ATTRIBUTE (`{{ moneypattern … }}`, no surrounding
// `pattern="…"` in the template source) -- confirmed empirically, a
// template.HTML value substituted inside hand-written quotes still gets
// escaped the same way a plain string does.
func MoneyPatternAttr(decimals int, signed bool) template.HTMLAttr {
	p := MoneyPattern(decimals)
	if signed {
		p = "-?" + p
	}
	return template.HTMLAttr(`pattern="` + p + `"`)
}

// MoneyPatternLocalIn is MoneyPattern with either '.' or ',' as the decimal
// separator. Only for fields whose value is read by a parser that accepts
// both: window.utCurrency.toMinor (web/public/app.js) -- the item editor's
// variant price/cost grid (ut-docs#2815: a German tablet keyboard types
// "3,50", which the dot-only pattern refused) -- or ParseMoneyMajor on the
// server (item cost, modifier option price; ut-docs#2819). A field parsed
// server-side with strconv.ParseFloat must keep MoneyPattern.
//
// A digit is 0-9, Arabic or Persian, and ٫ is a decimal mark, as the readers
// take them (ut-docs#9013). The same in every locale: any till's on-screen
// keyboard can be switched to Arabic.
//
// The locale is the one the page is drawn in. It matters only for a
// three-decimal currency: a separator
// followed by exactly three digits is accepted only when it is the
// locale's own decimal separator ("1,250" on a French till, "1.250" on an
// English one); the other one would be that locale's thousands form and
// is refused, as ParseMoneyMajorIn refuses it. One or two digits follow
// either separator.
func MoneyPatternLocalIn(decimals int, locale string) string {
	if decimals <= 0 {
		return digitClass + `+`
	}
	if decimals == 3 {
		own, other := ".", ","
		if _, dec := numberSeparators(locale); dec == ',' {
			own, other = ",", "."
		}
		return digitClass + `+([` + own + arabicDecimalMark + `]` + digitClass + `{1,3}|` +
			regexp.QuoteMeta(other) + digitClass + `{1,2})?`
	}
	return digitClass + `+([.,` + arabicDecimalMark + `]` + digitClass + `{1,` + strconv.Itoa(decimals) + `})?`
}

// digitClass is one typed digit in an input pattern: 0-9, Arabic-Indic or
// Persian, written as literal characters Go and a browser both read
// (ut-docs#9013). Every pattern here must accept exactly what its reader
// reads: toMinor turns an unreadable amount into 0.
const (
	digitClass        = "[0-9\u0660-\u0669\u06F0-\u06F9]"
	arabicDecimalMark = "\u066B"
)

// MoneyPatternLocalAttrIn is the whole-attribute form of
// MoneyPatternLocalIn (see MoneyPatternAttr for why the whole attribute;
// signed prepends `-?` the same way, for a shift adjustment --
// ut-docs#2925); {{ moneypatternlocal }} is bound to the request locale.
// It also emits data-money-local, which opts the field into app.js's
// shop-language "invalid amount" message (ut-docs#2819) in place of the
// browser's own "Please match the requested format", which is in the
// device's OS language and doesn't say that a comma is fine.
func MoneyPatternLocalAttrIn(decimals int, signed bool, locale string) template.HTMLAttr {
	p := MoneyPatternLocalIn(decimals, locale)
	if signed {
		p = "-?" + p
	}
	return template.HTMLAttr(`pattern="` + p + `" data-money-local`)
}

// MaxMoneyMinor is the largest amount, in minor units, a typed money field
// is read as: 2^53-1, the largest integer a browser holds exactly.
const MaxMoneyMinor = 1<<53 - 1

// ParseMoneyMajorIn is the server-side reader for a MoneyPatternLocal
// field on a till whose screens run in locale: a non-negative major-unit
// amount with '.' or ',' as the decimal separator and at most `decimals`
// fraction digits, returned in minor units. Integer arithmetic only --
// strconv.ParseFloat also accepts "1e3", "0x10", "NaN" and "Inf", which no
// money field should (ut-docs#2819). Anything outside the grammar is an
// error, never 0. Thousands separators are refused, and so are a leading
// minus (no field read here allows one) and an amount above MaxMoneyMinor.
//
// One or two digits after either separator are decimals in every locale.
// A separator followed by exactly THREE digits (possible only on a
// three-decimal currency: KWD, BHD, TND ...) is read by the locale: it is
// the decimal separator when it is the locale's own ("1,250" on a French,
// German or Turkish till is 1.250; "1.250" on an English one), and refused
// as ambiguous when it is the other one, which is that locale's thousands
// form. So the till always reads back what it prefills (LocalizeMajor), and
// never takes 1250 dinars for 1.250.
//
// Arabic and Persian digits read as 0-9 and ٫ (U+066B) as the locale's own
// decimal separator, so it is never the ambiguous one; ٬ and ، stay refused
// (ut-docs#9013, numtext.Latin). Do not call numtext.Latin on text before
// passing it here: only this reader knows the locale's mark.
func ParseMoneyMajorIn(raw string, decimals int, locale string) (int64, error) {
	_, dec := numberSeparators(locale)
	s := numtext.Latin(strings.TrimSpace(raw), dec)
	if decimals < 0 {
		decimals = 0
	}
	whole, frac := s, ""
	if i := strings.IndexAny(s, ".,"); i >= 0 {
		whole, frac = s[:i], s[i+1:]
		if frac == "" || len(frac) > decimals {
			return 0, fmt.Errorf("invalid amount %q", raw)
		}
		if len(frac) == 3 {
			if s[i] != dec {
				return 0, fmt.Errorf("ambiguous amount %q", raw)
			}
		}
	}
	if whole == "" || !allDigits(whole) || !allDigits(frac) {
		return 0, fmt.Errorf("invalid amount %q", raw)
	}
	frac += strings.Repeat("0", decimals-len(frac))
	// The same ceiling as the browser's reader (Number.MAX_SAFE_INTEGER in
	// window.utCurrency.parseMinor), so the two never disagree on a large
	// amount: anything above it is refused, as is anything ParseInt cannot
	// hold.
	minor, err := strconv.ParseInt(whole+frac, 10, 64)
	if err != nil || minor > MaxMoneyMinor {
		return 0, fmt.Errorf("invalid amount %q", raw)
	}
	return minor, nil
}

// StripGrouping removes the locale's thousands separator from an amount
// written with well-formed grouping in 0-9 ("1,234.50"; "1.234,50" on a
// German till), and returns anything else unchanged, for ParseMoneyMajorIn
// to judge. A lone group with no fraction ("1,234") is left alone on every
// currency: it may be a mistyped decimal, and ParseMoneyMajorIn refuses it.
func StripGrouping(s, locale string) string {
	group, dec := numberSeparators(locale)
	whole, frac, hasFrac := strings.Cut(s, string([]byte{dec}))
	parts := strings.Split(whole, string([]byte{group}))
	if len(parts) < 2 || (len(parts) == 2 && !hasFrac) {
		return s
	}
	for i, p := range parts {
		if !allDigits(p) || (i > 0 && len(p) != 3) || (i == 0 && (p == "" || len(p) > 3 || p[0] == '0')) {
			return s
		}
	}
	joined := strings.Join(parts, "")
	if hasFrac {
		joined += string([]byte{dec}) + frac
	}
	return joined
}

// ParseMoneyMajor is ParseMoneyMajorIn for a value that is not shown in a
// locale's separator: a dot is the decimal separator of a three-digit
// fraction (a percent, a plugin view's plain-dot money field, a stored
// value). A handler reading a field prefilled with LocalizeMajor uses
// ParseMoneyMajorIn with the request's locale.
func ParseMoneyMajor(raw string, decimals int) (int64, error) {
	return ParseMoneyMajorIn(raw, decimals, "")
}

// PercentPatternLocal is the input pattern for a percentage field (a
// promotion percent, a payment-fee percent, a tax rate): digits with an
// optional '.', ',' or ٫ and at most two fraction digits -- the grammar
// ParsePercentBP reads (ut-docs#2954, ut-docs#9013).
const PercentPatternLocal = digitClass + `+([.,` + arabicDecimalMark + `]` + digitClass + `{1,2})?`

// PercentPatternLocalAttr is the whole-attribute form of PercentPatternLocal
// (see MoneyPatternAttr for why the whole attribute). Like
// MoneyPatternLocalAttr it opts into app.js's shop-language message instead
// of the browser's own (device OS language), but as data-money-local=
// "percent": a percent always takes two decimals, so it reads
// <body data-percent-invalid> (the "dot or a comma before the decimals"
// text) even on a 0-decimal-currency shop, whose money message says
// "whole number" (ut-docs#2954 review).
func PercentPatternLocalAttr() template.HTMLAttr {
	return template.HTMLAttr(`pattern="` + PercentPatternLocal + `" data-money-local="percent"`)
}

// ParsePercentBP is the server-side reader for a PercentPatternLocal field:
// a non-negative percentage with '.' or ',' as the decimal separator and at
// most two fraction digits, returned in basis points (1% = 100). Same
// integer grammar as ParseMoneyMajor with two decimals -- no
// strconv.ParseFloat, so "1e3", "NaN" and "Inf" are refused and 8.5% is
// exactly 850, never 849 (ut-docs#2954). Range checks (e.g. <= 100%) are
// the caller's.
func ParsePercentBP(raw string) (int64, error) {
	bp, err := ParseMoneyMajor(raw, 2)
	if err != nil {
		return 0, fmt.Errorf("invalid percent %q", raw)
	}
	return bp, nil
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// LocalizeMajor swaps the '.' of a FormatMajorPlain/MoneyPlaceholder string
// for the locale's decimal separator (ut-docs#2818): a German till's money
// input shows "4,00", not an English-style "4.00" its own keyboard can't
// type. Only the separator changes -- no grouping -- so use it only on a
// MoneyPatternLocal field, whose reader (window.utCurrency.toMinor or
// ParseMoneyMajor) accepts either separator; a dot-only MoneyPattern field
// keeps the plain string.
func LocalizeMajor(plain, locale string) string {
	if _, dec := numberSeparators(locale); dec != '.' {
		return strings.Replace(plain, ".", string(dec), 1)
	}
	return plain
}

// FormatPercentBP renders a basis-point rate as a two-decimal percent in
// the locale's decimal separator and CLDR sign placement (ut-docs#4176,
// ut-docs#4281): 750 is "7.50%" on en, "7,50%" on pt, "7,50 %" on de/es/fr
// and "%7,50" on tr. PRINT-SAFE: Latin digits, an ASCII "%" and an ASCII
// space before it (an ASCII-charset ESC/POS printer prints NBSP as "?"), so
// fa/ar keep "7.50%". On-screen callers use FormatPercentBPDisplay.
func FormatPercentBP(bp int64, locale string) string {
	return formatPercent(fmt.Sprintf("%.2f", float64(bp)/100), locale, false)
}

// FormatPercentBPDisplay is FormatPercentBP for the screen (ut-docs#4281):
// the same placement, but with the locale's real affix -- NBSP (U+00A0)
// before "%" on de/es, U+202F on fr -- plus the locale's digit shape and
// the Arabic percent sign U+066A on fa/ur/ps/ar ("۷٫۵۰٪"). Never use it on
// a print path.
func FormatPercentBPDisplay(bp int64, locale string) string {
	return formatPercent(fmt.Sprintf("%.2f", float64(bp)/100), locale, true)
}

// FormatPercentDisplay is the on-screen percent for an already-shaped plain
// decimal string with a dot separator, such as taxrate.FormatPercent's
// "7.5", "20" or "-3" (ut-docs#4281): the locale's separator, sign
// placement and digit shape, as FormatPercentBPDisplay.
func FormatPercentDisplay(plain, locale string) string {
	return formatPercent(plain, locale, true)
}

// formatPercent is the shared body of the percent formatters: separator via
// LocalizeMajor, affix via percentAffix, and (display only) digit shape. A
// leading minus stays first, before any prefix sign.
func formatPercent(plain, locale string, display bool) string {
	neg := strings.HasPrefix(plain, "-")
	plain = strings.TrimPrefix(plain, "-")
	prefix, suffix := percentAffix(locale, display)
	out := prefix + LocalizeMajor(plain, locale) + suffix
	if display {
		out = LocalizeDigits(out, locale)
	}
	if neg {
		out = "-" + out
	}
	return out
}

// percentAffix returns the text before and after a percent's number for a
// locale (ut-docs#4281), keyed by base language like numberSeparators and
// localeDigits. display selects the screen glyphs; print gets ASCII only.
func percentAffix(locale string, display bool) (prefix, suffix string) {
	lang := strings.ToLower(locale)
	if i := strings.IndexAny(lang, "-_"); i > 0 {
		lang = lang[:i]
	}
	switch lang {
	case "tr":
		return "%", ""
	case "de", "es":
		if display {
			return "", "\u00a0%"
		}
		return "", " %"
	case "fr":
		if display {
			return "", "\u202f%"
		}
		return "", " %"
	case "fa", "ur", "ps", "ar":
		if display {
			return "", "\u066a"
		}
	}
	return "", "%"
}

// MoneyPlaceholderLocalAttr is MoneyPlaceholderAttr for a MoneyPatternLocal
// field: the example amount in the locale's decimal separator
// (ut-docs#2818). Template callers use {{ moneyplaceholderlocal … }}, which
// binds the request's locale.
func MoneyPlaceholderLocalAttr(decimals int, example int64, locale string) template.HTMLAttr {
	return template.HTMLAttr(`placeholder="` + LocalizeMajor(MoneyPlaceholder(decimals, example), locale) + `"`)
}

// MoneyPlaceholderAttr renders the whole `placeholder="…"` HTML attribute
// for an example major-unit amount (may be negative) -- see
// MoneyPlaceholder. Same template.HTMLAttr reasoning as MoneyPatternAttr
// (the placeholder is plain digits/'.'/'-' so escaping is harmless here
// too, but the WHOLE-attribute convention is kept consistent between the
// two so a template author reaches for the right one without re-deriving
// which is safe).
func MoneyPlaceholderAttr(decimals int, example int64) template.HTMLAttr {
	return template.HTMLAttr(`placeholder="` + MoneyPlaceholder(decimals, example) + `"`)
}

// QuantityPatternAttr is the whole `pattern` attribute of a typed quantity or
// count field: {{ qtypattern decimals signed }}. Own digits and ٫ as
// numtext.ParseQuantity reads them (ut-docs#9013); a comma is not accepted.
// A signed pattern starts with exactly "-?", which osk.js (isSigned) looks
// for. No data-money-local: it is not an amount.
func QuantityPatternAttr(decimals int, signed bool) template.HTMLAttr {
	p := digitClass + `+`
	if decimals > 0 {
		p += `([.` + arabicDecimalMark + `]` + digitClass + `{1,` + strconv.Itoa(decimals) + `})?`
	}
	if signed {
		p = "-?" + p
	}
	return template.HTMLAttr(`pattern="` + p + `"`)
}

// NumberPatternAttr is the `pattern` attribute of a plugin screen's number
// field ({{ numberpattern }}): signed, dot, comma or ٫, any number of decimals
// -- what pluginview.DecodeForm reads.
func NumberPatternAttr() template.HTMLAttr {
	return template.HTMLAttr(`pattern="-?` + digitClass + `+([.,` + arabicDecimalMark + `]` + digitClass + `+)?"`)
}
