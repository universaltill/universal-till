package httpx

import "strings"

// The thousands and decimal separators of a locale's Latin digits, region
// included (ut-docs#9004).
//
// Source: Unicode CLDR 49.1.0, the extract that money_placement.go names;
// TestNumberSeparators_EveryCLDRLocale holds the lists below to all its
// locales. A locale that is not listed takes the answer of its language; a
// language that is not listed writes 1,234.56. The till uses one kind of
// space and of apostrophe for both.
//
// "pt" is European Portuguese here, as in moneySignPlaces.
var separatorsByLocale = func() map[string][2]byte {
	m := map[string][2]byte{}
	add := func(thousands, decimal byte, list string) {
		for _, l := range strings.Fields(list) {
			m[l] = [2]byte{thousands, decimal}
		}
	}
	// 1.234,56
	add('.', ',',
		` ast az bs ca da de dsb el en-at en-be en-de en-dk en-es en-id en-it en-nl en-pl en-ro en-si `+
			` es eu fo fr-lu fr-ma fur fy hr hsb ia id is it jgo jv kgp kkj kl ku lb lij lld ln lo lu `+
			` mgh mk ms-bn ms-id mua nds nl nnh pms pt-br qu-bo rn ro rw sc scn seh sg sl sr su sw-cd `+
			` tr vi vmw wo yrl `)
	// 1 234,56
	add(' ', ',',
		` ady af agq ba bas be bg blo br bua cs cv dua dyo en-cz en-ee en-fi en-fr en-ge en-hu en-lt `+
			` en-lv en-no en-pt en-se en-sk en-ua en-za eo es-cr et ewo ff fi fr gl hu hy ie ka kab `+
			` kbd kea kk ksf ksh ky lt lv nb nmg nn no oc os pl prg pt rm ru sah se shi sk smn sq sv `+
			` szl tg tk tok tt tzm uk uz vec yav zgh `)
	// 1 234.56
	add(' ', '.', ` dje khq kk-arab mfe ses to twq tyv xh `)
	// 1'234.56 and 1'234,56
	add('\'', '.', ` de-ch de-li en-ch fr-ch gsw it-ch `)
	add('\'', ',', ` lmo wae `)
	// 1,234.56 where the language itself writes it differently
	add(',', '.',
		` es-419 es-br es-bz es-cu es-do es-gt es-hn es-mx es-ni es-pa es-pe es-pr es-sv es-us ff-adlm `+
			` fr-rw uz-arab `)
	return m
}()

// numberSeparators returns the thousands and decimal separator for locale, in
// any letter case, with "-" or "_". A locale written in its own digits
// (localeDigits) always gets ',' and '.': LocalizeDigits turns exactly those
// two into its own marks.
func numberSeparators(locale string) (thousands, decimal byte) {
	if localeDigits(locale) == nil {
		l := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(locale)), "_", "-")
		for l != "" {
			if s, ok := separatorsByLocale[l]; ok {
				return s[0], s[1]
			}
			l = l[:max(strings.LastIndexByte(l, '-'), 0)]
		}
	}
	return ',', '.'
}
