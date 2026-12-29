# Thousands and decimal separators follow the region (ut-docs#9004)

Planned release: till 0.48.0. Base: the joined branch for 0.47.0, with the regional tests of the currency sign merged in.

`numberSeparators` looked at the language only. It has its own file now, `internal/httpx/number_separators.go`, with lists
from the same CLDR 49.1.0 extract as the currency sign. A locale that is not listed takes the answer of its language.
Go is the only place with the rule: the page hands the two marks to the browser code.

- es-MX 1,234.56, de-CH, fr-CH and it-CH 1'234.56, pt-BR 1.234,56.
- Languages without a region gain too: Polish, Swedish, Russian and others had the English marks.
- Unchanged: every language and country preset the till ships.
- A shop that chose such a region itself sees the change after the update, also without a language pack. en-ZA becomes
  1 234,56, as in CLDR.
- Typed amounts: with two decimals a dot and a comma are both read, as before. With three decimals (KWD) the region's own
  decimal mark decides: "1.250" is 1.250 for es-MX, and "1,250" is refused.
- Languages with their own digits (Arabic, Persian, Urdu, Pashto) keep ٬ and ٫ in every region.

## Not part of it

The digit shape per region (CLDR has Latin digits for ar-AE and ar-MA), the space before a percent sign per region, and
CLDR's rule that Spanish or Polish leave a four-digit number ungrouped.

## Proof

Red first: 747 lines, among them `es-MX: ".,", CLDR ",."` and `es-mx: "1,250" read as 1250, want it refused`. The test
goes over every locale of the extract, as written, in small letters and with "_". The browser code is compared with Go for
every currency in 22 locales.

The ut-cloud copy for the receipt preview is under the same card; it can merge before or after this branch.

Independent review: 1861dc27355de259c9d158fffb4c450d8f73a5f9 approved by agent a0b40dbe57c7faec2, no blocking finding. For the release notes: shops in such a region, en-ZA above all,
see new marks after the update. The stock count follows the new decimal mark too: on an
en-ZA till "1,234" is now read as 1.234 (it was refused before). ut-docs#9008 below answers that.

## Stock count note (ut-docs#9008)

Where the comma is the decimal mark, a count with exactly three digits after a comma or point gets a note, under the box and
in the review: how it was read, and what to type for the other number. It does not block, and the saved number is unchanged.
Where the point is the decimal mark there is no note, because there is one reading.

Proof: `TestStockCount_SaysHowItReadAnAmbiguousMark` red first; the stock-take browser spec green in German at 1024x600 and
360x740. The note is English only until the translation run; the German help has no stock-take section yet.

Independent review of the note: 3d6a405b32b7bb626eea145cb1bb55559a55a335 approved by agent a0b40dbe57c7faec2, no findings. The
browser spec ran before the last condition was added; CI or the joined head runs it again.
