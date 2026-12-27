# The currency sign follows the language (ut-docs#8976)

Independent review: approved (code) by a0b40dbe57c7faec2 at 9613ce3fd9be5d01318a28fe5fd76ef04e07fd38. Branch `feat/money-sign-by-language`, planned for v0.47.0.

A German till wrote "€4,32". German writes "4,32 €". The place of the sign came
from the currency table alone; the language only set the separators.

## Rule

`moneyPlacement(c, locale)` in `internal/httpx/money_placement.go` answers two
questions from its arguments only: does the sign follow the number, and what
stands between them. In order: a position the shop chose for its own symbol
wins; IRR, IRT, AED, SAR, IQD and AFN keep their own word after the number;
otherwise the language decides, for a symbol and for an ISO code alike.

Source: Unicode CLDR 49.1.0, npm package `cldr-numbers-full` 49.1.0 (SHA-256 in
the extract, `internal/httpx/testdata/cldr-49-currency-patterns.json`). A test
holds the lists to all 657 locales of that release.

| Language | CLDR | Before | Now |
|---|---|---|---|
| German, Spanish, Italian | `1.234,56 €` | `€1.234,56` | `1.234,56 €` |
| French, Portuguese (Portugal) | `1 234,56 €` | `€1 234,56` | `1 234,56 €` |
| Greek | `1.234,56 €` | `€1,234.56` | `1.234,56 €` |
| Arabic (screen) | number, then sign | sign, then number | number, then sign |
| Dutch, German (Austria, Switzerland) | `€ 1.234,56` | `€1.234,56` | `€ 1.234,56` |
| English, Turkish, Persian, Chinese, Malay | sign first, no space | same | no change |

This holds for every currency. Codes move too: `4,32 KWD`-style in German.
The space is U+00A0 on screen, so an amount never breaks over two lines.

## Paper

- `FormatMoneyPrint` and the printed invoice (`FormatMoneyPaper`) use a plain
  space: `utf8` printers get the bytes as they are, and not every code page has
  U+00A0. A sign the printer lacks is still replaced by the code.
- Arabic, Persian and Urdu paper is unchanged: it is drawn left to right
  without bidi, so the sign stays on the left, where a reader expects it.
- An amount can be one column wider. `kvRow` and `layoutLine` measure the
  amount, so rows stay inside the paper width (test on a German receipt).

## Not changed

- Reading typed amounts. One consequence of Greek's decimal comma: in a
  three-decimal currency on a Greek till "1,250" is now 1.250 and "1.250" is
  refused, as on a German till. Greek is not shipped as a till language yet.
- CSV exports, stored data, the signing service and payment providers: they
  use minor units or `FormatMajorPlain`. A test fails if a package outside the
  screens, or a CSV row, calls the formatter.

## Differences from CLDR that stay

- The minus leads the whole amount in every language (#3880). Dutch and Swiss
  patterns put it after the sign.
- Four-digit amounts are grouped (`1.234,56 €`) in Spanish, Italian and
  Portuguese, where CLDR starts at five digits. The French group mark is a
  plain space, CLDR has U+202F.
- "pt" is European Portuguese here, Brazilian in CLDR; "pt-BR" has its own row.
  Swiss and Austrian separators still follow Germany's.

## Risks

- A shop in one of these languages sees and prints another form after the
  update. A shop that set its own symbol keeps its position.
- ut-cloud holds a copy of this formatter for the receipt preview
  (`internal/receiptpreview/tillprint`); its mirror test turns red when this
  merges, until the preview has both rules (ut-docs#3387).
- The till sends no receipts by email, so there was nothing to change there.

## Second state, after the first review round (a96d4719: not approved)

- Arabic screens: a code or sign after the number is one right-to-left isolate (U+2067 ... U+2069), in Go and in app.js.
  Measured in Chrome in the page, in `<bdi>` and under `dir="ltr"`: bare text and a leading U+200F change order between
  them, the isolate does not. A word in Arabic script stays bare, as before.
- Paper: when the printer lacks the shop's own symbol, the code printed instead keeps the position the shop chose.
- New tests for the printed invoice and the settings examples. With the screen formatter put back in the invoice (total
  and unit price) and the isolate taken out of the examples, both fail.
- Red first: `before in de-DE: "4,32 EUR", want "EUR 4,32"`; `got "١٢٫٥٠\u00a0€" want "\u2067١٢٫٥٠\u00a0€\u2069"`.
- Accepted, on card ut-docs#8983: very wide amounts in the Z-report's VAT table are cut one column earlier, and the left
  column of two-column reports shifts from 10,000.00 EUR on.

Independent review of this state: approved (code) by a0b40dbe57c7faec2 at 9613ce3fd9be5d01318a28fe5fd76ef04e07fd38.
