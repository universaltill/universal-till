package httpx

import (
	"encoding/json"
	"html/template"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The locales the till ships, plus the comma-decimal ones its number rules
// know (a shop may run its screens in any of them).
var moneyRoundTripLocales = []string{"en", "en-GB", "ar", "fa", "tr", "tr-TR", "de", "de-DE", "fr", "fr-TN", "es", "it", "nl", "pt", ""}

// Money review H2. On a three-decimal currency a separator followed by
// exactly three digits is a decimal separator only when it is the till
// locale's own: on a French, German or Turkish till "1,250" IS 1.250 and
// "1.250" (their thousands form) is the ambiguous one; on an English till
// the reverse. One or two digits after either separator are decimals
// everywhere, as on a two-decimal till.
func TestParseMoneyMajorIn_ThreeDecimalsFollowTheLocale(t *testing.T) {
	for _, loc := range []string{"fr", "de", "tr", "fr-TN", "es", "it", "nl", "pt"} {
		for raw, want := range map[string]int64{"1,250": 1250, "0,005": 5, "3,563": 3563, "1,25": 1250, "1.25": 1250, "1,5": 1500, "2": 2000} {
			if got, err := ParseMoneyMajorIn(raw, 3, loc); err != nil || got != want {
				t.Errorf("%s: ParseMoneyMajorIn(%q, 3) = %d, %v; want %d", loc, raw, got, err, want)
			}
		}
		for _, bad := range []string{"1.250", "0.005", "12.345", "1.2345", "1,2345", "1.250,5"} {
			if got, err := ParseMoneyMajorIn(bad, 3, loc); err == nil {
				t.Errorf("%s: ParseMoneyMajorIn(%q, 3) = %d, want a refusal", loc, bad, got)
			}
		}
	}
	for _, loc := range []string{"en", "en-GB", "ar", "fa", ""} {
		for raw, want := range map[string]int64{"1.250": 1250, "0.005": 5, "3.563": 3563, "1,25": 1250, "1.25": 1250, "1.5": 1500, "2": 2000} {
			if got, err := ParseMoneyMajorIn(raw, 3, loc); err != nil || got != want {
				t.Errorf("%s: ParseMoneyMajorIn(%q, 3) = %d, %v; want %d", loc, raw, got, err, want)
			}
		}
		for _, bad := range []string{"1,250", "0,005", "12,345", "1.2345", "1,250.5"} {
			if got, err := ParseMoneyMajorIn(bad, 3, loc); err == nil {
				t.Errorf("%s: ParseMoneyMajorIn(%q, 3) = %d, want a refusal", loc, bad, got)
			}
		}
	}
	// Two decimals: unchanged in every locale.
	for _, loc := range moneyRoundTripLocales {
		for raw, want := range map[string]int64{"12,50": 1250, "12.50": 1250, "3,5": 350} {
			if got, err := ParseMoneyMajorIn(raw, 2, loc); err != nil || got != want {
				t.Errorf("%s: ParseMoneyMajorIn(%q, 2) = %d, %v; want %d", loc, raw, got, err, want)
			}
		}
		for _, bad := range []string{"1,250", "1.250"} {
			if got, err := ParseMoneyMajorIn(bad, 2, loc); err == nil {
				t.Errorf("%s: ParseMoneyMajorIn(%q, 2) = %d, want a refusal", loc, bad, got)
			}
		}
	}
}

// The till must be able to read back what it prefills: for every locale and
// 0, 2 and 3 decimals, parse(prefill(x)) == x, and the prefill passes the
// field's own pattern. The first L1 fix broke this for comma-decimal locales
// on three decimals (Tunisia: TND on a French till).
func TestMoneyPrefill_RoundTripsInEveryLocale(t *testing.T) {
	locales := append([]string{}, moneyRoundTripLocales...)
	locales = append(locales, AvailableLocales()...)
	for _, loc := range locales {
		for _, d := range []int{0, 2, 3} {
			re := regexp.MustCompile("^(?:" + MoneyPatternLocalIn(d, loc) + ")$")
			for _, x := range []int64{0, 5, 50, 250, 1000, 1250, 3563, 12345, 999999, 1234567} {
				prefill := LocalizeMajor(FormatMajorPlain(x, d), loc)
				got, err := ParseMoneyMajorIn(prefill, d, loc)
				if err != nil || got != x {
					t.Errorf("locale %q, %d decimals: parse(prefill(%d)) = parse(%q) = %d, %v", loc, d, x, prefill, got, err)
				}
				if !re.MatchString(prefill) {
					t.Errorf("locale %q, %d decimals: the field pattern %q refuses the till's own prefill %q", loc, d, re.String(), prefill)
				}
			}
		}
	}
}

// The field pattern says the same as the parser.
func TestMoneyPatternLocalIn_ThreeDecimals(t *testing.T) {
	comma := regexp.MustCompile("^(?:" + MoneyPatternLocalIn(3, "fr") + ")$")
	dot := regexp.MustCompile("^(?:" + MoneyPatternLocalIn(3, "en") + ")$")
	for s, want := range map[string][2]bool{
		"1,250": {true, false}, "1.250": {false, true}, "1,25": {true, true}, "1.25": {true, true},
		"2": {true, true}, "1,2345": {false, false}, "1.2345": {false, false},
	} {
		if comma.MatchString(s) != want[0] {
			t.Errorf("fr pattern on %q = %v, want %v", s, !want[0], want[0])
		}
		if dot.MatchString(s) != want[1] {
			t.Errorf("en pattern on %q = %v, want %v", s, !want[1], want[1])
		}
	}
	for _, loc := range []string{"fr", "en"} {
		if got := MoneyPatternLocalIn(2, loc); got != `[0-9٠-٩۰-۹]+([.,٫][0-9٠-٩۰-۹]{1,2})?` {
			t.Errorf("MoneyPatternLocalIn(2, %s) = %q", loc, got)
		}
		if got := MoneyPatternLocalIn(0, loc); got != `[0-9٠-٩۰-۹]+` {
			t.Errorf("MoneyPatternLocalIn(0, %s) = %q", loc, got)
		}
	}
}

// The templates' {{ moneypatternlocal }} is bound to the request's locale.
func TestFuncsFor_MoneyPatternLocalIsBoundToTheLocale(t *testing.T) {
	for locale, want := range map[string]string{
		"tr": `pattern="[0-9٠-٩۰-۹]+([,٫][0-9٠-٩۰-۹]{1,3}|\.[0-9٠-٩۰-۹]{1,2})?" data-money-local`,
		"fr": `pattern="[0-9٠-٩۰-۹]+([,٫][0-9٠-٩۰-۹]{1,3}|\.[0-9٠-٩۰-۹]{1,2})?" data-money-local`,
		"en": `pattern="[0-9٠-٩۰-۹]+([.٫][0-9٠-٩۰-۹]{1,3}|,[0-9٠-٩۰-۹]{1,2})?" data-money-local`,
	} {
		fn, ok := FuncsFor(locale)["moneypatternlocal"].(func(int, bool) template.HTMLAttr)
		if !ok {
			t.Fatalf("moneypatternlocal has an unexpected type: %T", FuncsFor(locale)["moneypatternlocal"])
		}
		if got := string(fn(3, false)); got != want {
			t.Errorf("%s: moneypatternlocal 3 = %s, want %s", locale, got, want)
		}
		if got := string(fn(3, true)); !strings.HasPrefix(got, `pattern="-?[0-9٠-٩۰-۹]+(`) {
			t.Errorf("%s: signed moneypatternlocal 3 = %s", locale, got)
		}
	}
}

// The edges where the browser's reader (window.utCurrency.parseMinor) and
// this one must agree; the browser side of the same table is in
// internal/pages (TestUtCurrency_BrowserAndServerAgreeOnTheEdges); both read
// testdata/money_edges.json.
//
//   - the largest amount is 9007199254740991 minor units (2^53-1, the
//     browser's safe integer range): above it both refuse. Before, the
//     server read "999999999999999,999" as 999999999999999999 and refused a
//     16-digit whole number the browser accepted;
//   - a leading minus is refused here: ParseMoneyMajorIn reads fields that
//     do not allow one.
func TestParseMoneyMajorIn_EdgesSharedWithTheBrowser(t *testing.T) {
	raw, err := os.ReadFile("testdata/money_edges.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Text     string `json:"text"`
		Decimals int    `json:"decimals"`
		Locale   string `json:"locale"`
		OK       bool   `json:"ok"`
		Want     int64  `json:"want"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) < 134 {
		t.Fatalf("money_edges.json: %v (%d cases)", err, len(cases))
	}
	for _, c := range cases {
		got, err := ParseMoneyMajorIn(c.Text, c.Decimals, c.Locale)
		if c.OK && (err != nil || got != c.Want) {
			t.Errorf("%s, %d decimals: ParseMoneyMajorIn(%q) = %d, %v; want %d", c.Locale, c.Decimals, c.Text, got, err, c.Want)
		}
		if !c.OK && err == nil {
			t.Errorf("%s, %d decimals: ParseMoneyMajorIn(%q) = %d, want a refusal", c.Locale, c.Decimals, c.Text, got)
		}
	}
}
