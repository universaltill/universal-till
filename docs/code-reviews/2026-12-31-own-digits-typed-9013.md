# Typed Arabic and Persian digits in price, cash and quantity fields (ut-docs#9013)

Independent review on the stricter model (Fable) of work built by Sonnet Dev
agents and checked by two separate Tester passes. High risk: money parsing.
**Verdict: ready to commit** after the three small fixes below. One had a
failing test first.

The property reviewed: no typed input is stored as a different amount than the
operator typed; unreadable input is refused visibly, never read as 0, 1 or
another number. The review looked for a counter-example by reading the code.

## What shipped

- `internal/numtext` (new, standard library only): `Latin` rewrites `٠-٩`
  (U+0660–0669) and `۰-۹` (U+06F0–06F9) to `0-9` and `٫` (U+066B) to the
  caller's decimal mark. Nothing else is touched. `ParseQuantity` for typed
  quantities.
- `httpx.ParseMoneyMajorIn` folds first, with the locale's own decimal mark,
  then runs the grammar it already had. `ParsePercentBP` goes through it.
  `taxrate.ParsePercent`, the plugin setting number, the plugin screen number,
  the service charge rate, the item net quantity, the scan quantity, the basket
  line quantity and discount, and the stock adjust quantity fold the same way.
- The shared patterns (`moneypatternlocal`, `percentpatternlocal`, new
  `qtypattern` and `numberpattern`) accept what their readers read.
- Browser: `utCurrency.latinDigits`, used by `parseMinor`/`toMinor`, the stock
  count reader and the plugin stepper.
- No silent default: an unreadable scan quantity is a 400 (was 1), an
  unreadable line discount is a 400 with the unchanged basket and a reason
  (was 0, which removed the discount), an unreadable stock quantity is a 400.
- The line discount box is a text box with a whole-number pattern (was
  `type="number"`, which hands over "" for Arabic digits).
- Import "fix a row" price: the strict money reader, after the shop currency
  symbol and well-formed thousands grouping are taken off
  (`parseCorrectedPrice`, `httpx.StripGrouping`).
- Help topics and 8 regenerated screenshots with the manifest.

## Findings

| # | Severity | Finding | Outcome |
|---|---|---|---|
| 1 | Medium | `numtext.ParseQuantity` handed the text to `strconv.ParseFloat`, which reads `1_0` as 10 and `0x1p4` as 16. Reachable from the basket quantity box and the scan and stock quantity posts: htmx posts on `change` and a direct post do not go through the field pattern. The same reading was on `main` (plain `ParseFloat` at the three call sites), so this change did not add it, but it is a counter-example to the property and the fix is local. | **Fixed.** Failing test first (`TestParseQuantity`: `1_0`, `١_٠`, `0x10`, `0x1p4`, `0X1P4`). `ParseQuantity` now refuses anything but digits, a sign, `.` and an exponent. |
| 2 | Low | `1e3` is still read as 1000 by `ParseQuantity`. | **Accepted, follow-up card.** It is the value the text states, not another number, and it is pre-existing. It cannot be closed here: the till's own hidden fields (`modifier_picker.html`, `staff_picker.html`, the scan chooser) print a float with `{{ .Qty }}`, which writes `1e+06` for a large one, and that goes back through the same reader. `TestParseQuantity_ReadsWhatTheTillWrites` pins the round trip. A strict typed-quantity grammar needs those fields to print plain decimals first. |
| 3 | Low | `numtext.HasOwn` (and the `arabicThousands` constant) had no caller left: the design moved from "strict reader only when own digits are present" to "strict reader always" in the fix pass. | **Fixed.** Removed with its test. |
| 4 | Low | The three tests that drive `money_edges.json` (server, browser, pattern) accepted any file with 78 rows or more; the file has 134. Rows could be lost without a failure. Both runners do loop over every row, checked by reading them. | **Fixed.** Floor raised to 134 in all three. |
| 5 | Low | Import "fix a row": `1,234,567` (two or more groups, no fraction) is read as 1234567, though the shared reader refuses any grouping. | **Accepted.** Two separators of one kind cannot be a decimal mark, so there is one reading in every locale and every currency. One group with no fraction (`1,234`) is refused on every currency. File cells already read grouping. `StripGrouping` is new in this branch and has this one caller, so its last change (no `decimals` argument) touches nothing else. Only text in `0-9` is ungrouped; own digits with grouping go to the reader unchanged and are refused. |
| 6 | Low | Plugin stepper in the browser: `parseInt` reads `١٬٠٠٠` as 1 before a +/− tap, as it already read `1,000` as 1. The box shows the new value, and the server reader refuses the raw text. | Accepted, same as Latin input today. |
| 7 | Info | `e2e/tests/osk-one-field-interactive-1220.spec.ts`: the assertion on the discount box changed. See below. | Accepted. |

Checked and found sound:

- **What is folded.** Only the 20 digits and U+066B. No Unicode normalisation,
  so full-width and Devanagari digits stay and are refused (test rows for
  both). `٬` (U+066C) and `،` (U+060C) stay and are refused. No bidi control
  is trimmed: Go `TrimSpace` and JS `trim` leave U+200E/200F/061C/2066–2069,
  and the grammar refuses them. Invalid UTF-8 becomes U+FFFD in `strings.Map`
  and is refused.
- **Fold before the grammar, never after a lossy step.** True at every caller.
  `ParseMoneyMajorIn` is the only place that knows the locale's mark, and no
  caller folds before it. The service charge rate is folded before it is
  parsed and stored, so the row and sync hold `0-9`.
- **Decimals.** `٫` becomes the locale's own mark, so on a three-decimal
  currency `١٫٢٥٠` is 1.250 in every locale and is never the ambiguous
  separator; `1.٢٥٠` on a comma-decimal till is still refused as ambiguous. On
  a no-decimal currency `٤٥٫٠٠` is refused, as `45.00` is. Own-digit locales
  (`fa`, `ar`) use `.`.
- **Percent and tax rate.** `ParsePercentBP` reads through
  `ParseMoneyMajor(raw, 2)`; `taxrate.ParsePercent` folds to `.` and keeps its
  integer grammar. No float.
- **Browser against server.** `amountRe` is unchanged and runs on the folded
  text with the page's `data-number-decimal`. A missing mark leaves `٫` in
  place, which is refused.
- **Line discount.** Empty still means "no discount" (ut-docs#3297, the
  operator cleared the box). Blank or unreadable text is refused before
  anything changes; the quantity box and the steppers send the discount box
  along (`hx-include="closest tr"`), so an unreadable discount now stops them
  too instead of removing the discount. The cap check and the elevation gates
  run on the parsed value as before. There was no `badInput` guard in `main`;
  the one added and removed inside this branch is not in the diff.
- **Scan quantity 400.** Every hidden `qty` the till posts back comes from a
  quantity the handler already made positive, so the new refusal only meets
  typed text. The plain-text 400 shows in the `#pos-alert` banner.
- Stored, synced and printed values stay `0-9`. A Latin-locale till reads and
  shows what it did before; the patterns are wider, the same in every locale.
- No real shop name in test data, no secret. No file write, no relative path
  added.

## Pre-existing tests that changed

| Test | Change | Judgement |
|---|---|---|
| `taxrate_test.go` `TestParsePercent` | `١٩` moved from refused to read as 1900; Devanagari `१९` takes its place in the refused list | Required by the card. The refused list is no shorter. |
| Pattern strings in `httpx/currency_test.go`, `currency_three_decimals_test.go`, `currency_three_decimals_locale_test.go`, `catalog/cost_currency_test.go`, `catalog/money_comma_2819_test.go`, `currency_iso_pages_test.go`, `money_locale_call_sites_test.go`, `moneypattern_sweep_test.go` (const), `reports_page_test.go`, `shifts_page_test.go`, and four golden HTML files | Old pattern text replaced by the new one | The same assertion on the new text. Not weaker. |
| `moneypattern_sweep_test.go`, three "must not carry the two-decimal pattern" checks | Now `strings.Contains(tag, "{1,2}")` | Stronger: any two-decimal pattern fails, not one exact string. |
| `reports_page_test.go`, `shifts_page_test.go` "must not" checks | The forbidden string is the new two-decimal pattern | Equal. |
| Edge-row floors (`< 15`) in two tests | `< 78` by Dev, `< 134` by this review | Stronger. |
| `inventory_count_read_as_test.go` | Loads `window.utCurrency` beside the page's reader; new rows; asserts the page has no private copy of the digit rule | Stronger. The node-missing-under-CI failure is kept inside `nodeAndUtCurrency`. |
| `osk-one-field-interactive-1220.spec.ts` | `data-osk-type="number"` on the discount box became `type="text"` | The old line pinned how the keyboard rewrites a `type="number"` box, which this box no longer is. `probeField` still types into it through the keyboard. Not asserted any more: that the number pad, not the letter layout, opens for it. Covered by the box's `inputmode="numeric"` rule in `osk.js`, not by this spec. |

Nothing was deleted.

## Extra verification by the reviewer

- `go build ./...`, `gofmt -l internal/` (clean), `go vet` on the touched
  packages.
- `TZ=UTC go test ./internal/numtext/ ./internal/taxrate/ ./internal/pluginview/ ./internal/httpx/`: pass.
- `TZ=UTC go test ./internal/pages/ ./internal/pages/catalog/ -run '9013|OwnDigit|Edges|SharedPatterns|StockCount|TypedNumber|CorrectedPrice|LineHandler|ScanHandler|StockReceipt|ServiceCharge|Pattern|ParseSettingNumber|Line'`: pass, after the fixes.
- Finding 1: the new rows failed on the code as handed over
  (`ParseQuantity("1_0") = 10`, `("0x1p4") = 16`), pass after the fix.
- **Not run: the full Go suite and the e2e specs.** Six Go tests and one e2e
  spec fail on this UTC+3 machine on `main` too (ut-docs#8938). CI runs both.
  The two Tester passes ran the e2e spec and the driven checks.

## Known, not this change

- The on-screen number pad never sends a basket quantity or discount: it fires
  `input`, the boxes post on `change` (ut-docs#9063, to be confirmed on `main`).
- `POST /api/pos/discount` (whole sale) reads an unreadable value as 0. Nothing
  calls it. Follow-up.
- A file cell `45٫50` is read as 4550.00 by the `catimport` module
  (ut-docs#9061).
- The refusal text `osk.invalid_number` is English only until Weblate has it.
- The amount message says "a dot or a comma" while the Arabic comma `،` is
  refused. Product decision pending.
- The scan quantity box is still `type="number"` (BA scope, question Q3): the
  browser decides what can be typed there. Only the no-silent-default part
  applies to it.

## Follow-ups that need cards

1. A strict grammar for typed quantities (no exponent), with the hidden
   `{{ .Qty }}` fields printing plain decimals first (finding 2).
2. `POST /api/pos/discount` refuses an unreadable value, or the route goes.
3. The `، ` wording decision for the amount message.
4. Own digits in the remaining `type="number"` fields (scan quantity, refund
   quantity, cash-count pieces, set-up counters), after a device check.
5. An e2e assertion that the number pad opens for the line discount box.

## Commit notes

`guard-docs-shots.sh` is green through real regeneration. The commit must not
carry `Docs-Shots-Unchanged: true`.

Pre-flight: till user-visible behaviour — `web/help/en` topics (sell, payments, inventory, reports, tax-codes, plugins, country-settings) updated, 8 screenshots and manifest regenerated; `reference/` page n/a (no reference page describes typed number input); `README.md` n/a (no claim there went stale); `en.json` key n/a (`osk.invalid_number` already existed, with its meta entry; other locales come from Weblate); ADR n/a (no decision changed; ADR money rules kept: integer minor units, no float); plugin contract n/a (plugins still receive `0-9`); review record: this file; follow-ups: the five above as Backlog cards.
