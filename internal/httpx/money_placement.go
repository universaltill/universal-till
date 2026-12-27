package httpx

import (
	"strings"
	"unicode/utf8"
)

// Where a language writes the currency sign, and the space between the sign
// and the number.
//
// Source: Unicode CLDR 49.1.0, npm package cldr-numbers-full 49.1.0,
// main/<locale>/numbers.json, the standard currency pattern of the locale's
// default numbering system. The extract is
// testdata/cldr-49-currency-patterns.json, and
// TestMoneyPlacement_EveryCLDRLocale holds the lists below to all its
// locales. A locale that is not listed takes the answer of its language
// ("de-de" -> "de"); a language that is not listed writes the sign before the
// number without a space (English, Turkish, Persian, Chinese, Malay ...).
//
// One deliberate difference: "pt" is European Portuguese in this product, in
// CLDR it is Brazilian; "pt-br" has its own entry.
var moneySignPlaces = func() map[string]moneySignPlace {
	m := map[string]moneySignPlace{}
	add := func(p moneySignPlace, list string) {
		for _, l := range strings.Fields(list) {
			m[l] = p
		}
	}
	// "4,32 €"
	add(moneySignPlace{after: true, spaced: true},
		` ar asa ast az ba bas be bg br bs bua ca ce ckb cs cv da de dsb dua dyo el en-150 en-be `+
			` en-cz en-de en-dk en-ee en-es en-fi en-fr en-ge en-hu en-it en-lt en-lv en-no en-pl `+
			` en-pt en-ro en-se en-si en-sk en-ua eo es et eu ewo ff fi fo fr gl gsw he hr hsb hu hy `+
			` is it ka kea kk ksf ksh ku ky lb lij lld ln lt lv mk my nb nds nmg nn no pl pms prg pt `+
			` ro ru sah sc sd se sk sl smn sq sr sv szl tg tk tt tyv tzm uk uz vec vi vmw xog yav `)
	// "€ 4,32"
	add(moneySignPlace{spaced: true},
		` ady as bal-latn bgc blo bo brx csw de-at de-ch de-li en-at en-ch en-mv en-nl es-ar es-co `+
			` es-pe es-py es-uy fa-af ff-adlm fur fy gaa ha ia ie ii it-ch jgo jv kbd kek kgp kkj `+
			` ks-deva lag lkt lmo lrc mai mfe mg mgh mgo mi mn mni ms-bn mzn ne nl nnh nqo nso os `+
			` pa-arab ps pt-br qu quc raj rw sat scn sd-deva shn suz-sunu sw syr ta to und uz-arab wae `+
			` wo yi yrl za `)
	// "4.32€"
	add(moneySignPlace{after: true},
		` agq bez bn ccp dje kab khq kk-arab km ksb lg lu luo oc rn rwk sbp seh ses shi twq zgh `)
	// "€4.32" where the language itself writes it differently
	add(moneySignPlace{},
		` bn-in es-419 es-bo es-br es-bz es-cl es-cr es-cu es-do es-ec es-gq es-gt es-hn es-mx `+
			` es-ni es-pa es-pr es-sv es-us es-ve `)
	return m
}()

type moneySignPlace struct{ after, spaced bool }

func moneySignPlaceOf(locale string) moneySignPlace {
	l := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(locale)), "_", "-")
	for {
		if p, ok := moneySignPlaces[l]; ok {
			return p
		}
		i := strings.LastIndexByte(l, '-')
		if i < 0 {
			return moneySignPlace{}
		}
		l = l[:i]
	}
}

// MoneySignFollows reports whether locale writes the currency sign after the
// number.
func MoneySignFollows(locale string) bool { return moneySignPlaceOf(locale).after }

// moneyPlacement says whether c's sign follows the number in locale, and what
// stands between them. It reads nothing but its arguments.
//
// The language decides, for a symbol and for an ISO code alike, with two
// exceptions: a currency whose own word always follows the number
// (CurrencyInfo.Suffix: the rial and its neighbours), and a position the shop
// chose itself (CurrencyInfo.PlaceFixed). The space a language asks for is a
// no-break space (U+00A0), so an amount never breaks over two lines; paper
// gets a plain one (FormatMoneyPrint). A word or code never touches the
// digits.
func moneyPlacement(c CurrencyInfo, locale string) (after bool, gap string) {
	p := moneySignPlaceOf(locale)
	after = p.after
	if c.Suffix || c.PlaceFixed {
		after = c.Suffix
	}
	word := utf8.RuneCountInString(strings.TrimSpace(c.Display)) > 1
	switch {
	case p.spaced && (after == p.after || c.Suffix || word):
		return after, "\u00a0"
	case word, c.Suffix:
		return after, " "
	}
	return after, ""
}
