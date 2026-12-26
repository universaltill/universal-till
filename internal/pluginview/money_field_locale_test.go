package pluginview

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
)

// A plugin view's money field uses the request's locale on all three
// sides: the prefill (Prepare), the field pattern (the template's
// moneypatternlocal, bound to the same locale) and the reader (DecodeForm).
// Before, the prefill had a dot and the reader the dot rule, while the
// pattern followed the locale: on a Turkish or French till in a
// three-decimal currency the pattern refused the field's own prefill and
// the reader refused a typed "1,250".
func TestMoneyField_PrefillPatternAndReaderShareTheLocale(t *testing.T) {
	t.Cleanup(httpx.SnapshotStateForTests())
	currencies := map[int]string{0: "JPY", 2: "GBP", 3: "KWD"}
	for _, locale := range []string{"en", "en-GB", "ar", "fa", "tr", "de", "fr", "fr-TN", "es", "it", "nl", "pt"} {
		for decimals, code := range currencies {
			httpx.InitCurrency(code)
			httpx.InitCurrencyDecimalsInForce(code, decimals)
			pattern := regexp.MustCompile("^(?:" + httpx.MoneyPatternLocalIn(decimals, locale) + ")$")
			for _, x := range []int64{0, 5, 50, 250, 1000, 1250, 3563, 12345, 999999, 1234567} {
				raw := doc(fmt.Sprintf(`{"type":"form","action":"save","submit":{"literal":"Go"},"fields":[{"name":"p","label":{"literal":"P"},"kind":"money","value":%d}]}`, x))
				d, err := DecodeViewAnswer([]byte(raw), testCtx)
				if err != nil {
					t.Fatal(err)
				}
				prefill := d.Prepare(locale).Components[0].Fields[0].Value
				if !pattern.MatchString(prefill) {
					t.Errorf("%s, %d decimals: the field's pattern %s refuses its own prefill %q", locale, decimals, pattern, prefill)
				}
				s, err := DecodeForm(map[string][]string{"_action": {"save"}, "_kind.p": {"money"}, "p": {prefill}}, decimals, code, locale)
				if err != nil {
					t.Fatal(err)
				}
				if m, ok := s.Values["p"].(Money); !ok || m.Minor != x || len(s.Invalid) != 0 {
					t.Errorf("%s, %d decimals: read(prefill(%d)) = read(%q) = %#v, invalid %v", locale, decimals, x, prefill, s.Values["p"], s.Invalid)
				}
			}
		}
	}
}

// A typed three-decimal amount is read by the locale's own decimal sign.
func TestDecodeForm_ThreeDecimalMoneyFollowsTheLocale(t *testing.T) {
	read := func(locale, typed string) (int64, bool) {
		s, err := DecodeForm(map[string][]string{"_action": {"save"}, "_kind.p": {"money"}, "p": {typed}}, 3, "KWD", locale)
		if err != nil {
			t.Fatal(err)
		}
		m, ok := s.Values["p"].(Money)
		return m.Minor, ok && len(s.Invalid) == 0
	}
	for _, c := range []struct {
		locale, typed string
		want          int64
		ok            bool
	}{
		{"tr", "1,250", 1250, true}, {"tr", "1.250", 0, false}, {"fr", "1,250", 1250, true}, {"fr", "1.250", 0, false},
		{"en", "1.250", 1250, true}, {"en", "1,250", 0, false}, {"tr", "1,25", 1250, true}, {"en", "1,25", 1250, true},
	} {
		if got, ok := read(c.locale, c.typed); ok != c.ok || got != c.want {
			t.Errorf("%s %q = %d, accepted %v; want %d, %v", c.locale, c.typed, got, ok, c.want, c.ok)
		}
	}
}
