# The shop's own currency symbol (2026-12-25)

Branch `feat/shop-currency-symbol`, on top of the any-ISO-currency change
(`docs/code-reviews/2026-12-25-any-iso-currency.md`). That change writes
every newly offered currency with its ISO code and invents no symbols; this
one lets the shop type the symbol or word it uses.

## What changed

- New shop-wide setting `store.currency_own_symbol`
  (`common.KeyCurrencyOwnSymbol`), value `CODE:before:TEXT` or
  `CODE:after:TEXT`, empty for none. The currency code is inside the value,
  so the text applies to that currency only; every writer of
  `store.currency` (setup, import, cloud directive, raw table) is safe
  without knowing about it.
- `internal/httpx/currency.go`: `CurrencyOwnSymbolRecord`,
  `ParseCurrencyOwnSymbol`, `InitCurrencyOwnSymbol`, and
  `CurrencyInfo.withOwnSymbol`, used by `ActiveCurrency`, `FormatMoneyIn`
  and `FormatMoneyInDisplay`. `ActiveCurrency` feeds the Go formatters, the
  print formatter and the page's `data-currency-display` /
  `data-currency-suffix` attributes that `window.utCurrency` reads, so the
  browser follows without a script change.
- Text rule: 1 to 8 runes, each a letter, a combining mark, a currency sign,
  `.` or `/`. Digits (they would read as part of the amount), spaces, markup
  characters, control and bidi-control characters are refused. The same rule
  is applied when a stored record is read, so a malformed stored value is
  never written on a screen.
- Display modes: the own symbol applies under automatic and symbol; under
  code the ISO code is shown. The print path keeps its fallback to the code
  when the printer's charset cannot print the text or it is Arabic script.
- `RuntimeState.CurrencyOwnSymbol`, loaded and saved with the other state
  keys; published by `common.InitCurrencyFromState` and
  `publishCachedSettings` (the single publisher), so a pull from the main
  till or a cloud directive applies it through the settings re-derive.
- `POST /api/settings/save`: fields `currency_symbol`,
  `currency_symbol_position` and the marker `currency_symbol_set` (so an
  empty text clears). Bad text or position is a 400 before any PIN prompt.
  Saving another currency removes the old currency's symbol. Audited as
  `currency_own_symbol`. `POST /api/settings/upsert` refuses a malformed
  record.
- Settings card (in the currency display lock region), six locale keys with
  metadata, help (`web/help/en/display.md`), `CHANGELOG.md`.

## Not done

- No fully custom (non-ISO) currency: the code stays an offered ISO code.
- The setting is not in the agent settings list
  (`internal/data/agent_settings.go`), from which
  `docs/till-settings-registry.json` and `docs/shop-template-classes.json`
  are generated (`cmd/gen-settings-registry`). So it cannot be changed from
  the cloud or carried by a shop template yet; those files are unchanged.
- The boot-failure (recovery) screen publishes the display mode but not the
  own symbol.
- `FormatMoneyWith` (the pure form with explicit arguments) does not apply
  the own symbol.
- The live example line under **Currency display** still shows the till's
  symbol for the option "symbol" until the page reloads after a save.
- The settings screen was not driven in a browser; no browser test.

## Risks for the reviewer

- A shop can type a symbol that belongs to another currency (for example
  `$` on a euro till). The till does not judge that; receipts would then be
  misleading. The mode code and the stored sale's currency code are not
  affected.
- An amount of a plugin view that names the shop's own currency code now
  shows the shop's symbol too (`FormatMoneyIn`).

## Money review, first pass (same day)

- **M2 (fixed).** The text rule let through `.`, `/`, a combining mark
  alone, U+A4F8 (a Lisu tone letter that looks like a full stop) and texts
  made only of letters that read as digits. Now: at least one currency sign
  or one letter outside `ownSymbolDigitLookalikes` (l, I, O, o, the same
  shapes in Greek and Cyrillic, U+01C0, the Arabic alef); a combining mark
  only after a letter; modifier letters (category Lm) and U+A4F8..U+A4FD
  refused anywhere. The look-alike list is the common cases, not every
  confusable in Unicode. The same rule runs when a stored record is read.
- **M3 (fixed).** A cashier's symbol save could not go through: the PIN
  prompt posted back only currency, currency_display, country, region,
  taxRatePct and locale. It now carries the three symbol fields, and only
  when the save is a symbol save (the marker on another field's prompt
  would clear the symbol on approval; tested).
- **Two surviving mutants, now killed:** a lower-case code in a stored
  record is not a record (`TestCurrencyOwnSymbol_StoredCodeMustBeUpperCase`);
  when the currency and the symbol are saved together the symbol is recorded
  for the NEW currency (`TestSettingsSave_CurrencyOwnSymbol_SavedWithANewCurrency`).

## Tests

Red first: the httpx tests did not build (`CurrencyOwnSymbolRecord`
undefined); the pages tests were written before the handler code.
`internal/httpx/currency_own_symbol_test.go`,
`internal/pages/settings_currency_symbol_test.go`.

Independent review: pending.
