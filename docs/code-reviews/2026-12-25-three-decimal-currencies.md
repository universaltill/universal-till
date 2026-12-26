# Three-decimal currencies on the till (2026-12-25)

Branch `feat/three-decimal-currencies`, on top of the any-ISO-currency change
(`docs/code-reviews/2026-12-25-any-iso-currency.md`), which held the six
three-decimal currencies in the data file but did not offer them.

## What changed

- `internal/httpx/currencies.json`: BHD, JOD, KWD, LYD, OMR and TND are
  offered (the `not_offered` note is gone) with `decimals: 3` and
  `legacy_decimals: 2`. Earlier builds wrote any code they did not know with
  two decimals, so a till that already has sales under one of these codes
  keeps two decimals by the existing rule
  (`internal/pages/currency_decimals_in_force.go`); no new rule was added.
- `internal/httpx/currency.go`: the loader accepts an offered row with 0, 2
  or 3 decimals and refuses any other number (1 and 4 are refused).
- `internal/pages/payment_currency_decimals_gate.go` (new), called in
  `completeTender` right after the duplicate-voucher check and before any
  leg is authorized: when the currency in force has more than two decimals
  and a payment's method is a plugin payment entry, the whole tender is
  refused with a `paymentDeclinedError` carrying
  `pos.toast.payment_plugin_three_decimals` (402 on the till; the kiosk
  shows its generic declined text). A failed plugin-list read refuses the
  tender, as the authorize gate itself does.
- `internal/pluginview`: comment and test example only (the rule is unchanged:
  a plugin view may name only a currency the till offers; KWD now is one).
- Help (`web/help/en/display.md`), `CHANGELOG.md`, one locale key with its
  metadata.

## Why the payment plugin refusal

The authorize payload carries `amount` in minor units and `currency`
(`internal/pages/pos_api.go`). It does not carry the number of decimals, and
a plugin manifest has no field to declare which currencies or exponents the
plugin handles. A plugin written for 100 minor units to the major unit would
charge ten times off in a three-decimal currency; providers also have their
own rules for these currencies. Not one of the payment plugins was read or
run with three decimals in this change (they live in other repositories).
Refusing before the plugin is asked is the safe state; opening it needs a
manifest declaration and a test per plugin.

## What was checked with three decimals

- Formatting, printing form, typed-amount parsing and the input pattern
  (`internal/httpx/currency_three_decimals_test.go`).
- One sale end to end: typed price, 5 % included tax, total, cash change,
  stored sale, receipt (`TestKWDSale_EndToEnd`).
- Settings save for all six codes; pickers offer KWD and not a fund code.
- The plugin refusal: single plugin leg, split with cash first, cash alone,
  and a legacy two-decimal dinar till that is still asked.
- A search of Go code, templates and scripts for `/100`, `*100`, `%.2f`,
  `toFixed(2)` and `step="0.01"` on money found none; the browser helper
  (`web/public/app.js`, `window.utCurrency`) takes its decimals from the page.

## Not checked, not built

- **No cash rounding.** The smallest coin in these countries is larger than
  one minor unit (unverified per country; no source was read). The till has
  no cash-rounding feature for any currency, so a cash total is not rounded.
- **Cloud online payments** for a shop on one of these currencies were not
  read (the cloud's card code has a note that a zero- or three-decimal
  currency needs its exponent reviewed).
- The kiosk shows its generic declined text, not the specific message.
- The pay screen still shows plugin payment buttons on such a till; the
  refusal comes when one is used.
- Fiscal plugins and exports were not run with three decimals.
- The browser screens were not driven by hand or by a browser test.
- A till given one of these codes by hand on an earlier build, with no
  completed sale yet, moves to three decimals at the update; prices already
  entered then read ten times smaller (same rule and same risk as for the
  currencies without decimals in the first change).

## Money review, first pass (same day)

- **B1 (blocker, fixed).** `parseCurrencyDecimalsRecord` refused any number
  above 2, so the stored `KWD:3` was unreadable: after the first sale the
  next start took the till for one that keeps the earlier two decimals,
  showed 1250 fils as `KWD 12.50`, rewrote the record to `KWD:2` and opened
  the plugin gate. The limit is now 0 to 3.
  `TestCurrencyDecimalsInForce_ThreeDecimalRecordSurvivesRestarts` saves KWD
  through Settings, adds one sale and starts three times, reading the stored
  record back each time; it failed first with exactly that `KWD 12.50`.
  My first tests set the decimals in force by hand and never read a stored
  record back, which is why they missed it.
- **M1 (fixed): refunds.** Rule: a refund is in the SALE's currency, so the
  sale's currency decides. A payment plugin is asked to refund only when the
  sale's currency is written with at most two decimals
  (`saleCurrencyDecimals`: the decimals in force when the sale is in the
  till's own currency, else the data file's for the sale's code).
  `/api/refund` refuses with 409 and `refund.error.plugin_three_decimals`
  before the fiscal start and before any plugin is asked. A legacy
  two-decimal dinar till is still asked.
- **L1 (fixed).** A comma followed by exactly three digits (`1,250`) is
  refused on a three-decimal currency in `ParseMoneyMajor`, in
  `MoneyPatternLocal(3)` and in `window.utCurrency` (`app.js`), as a
  two-decimal till refuses it. `1.250`, `1,25` and `1,5` are read as before.
- **L2 (test added).** `TestPluginPaymentDecimalsGate_ReadFaultRefuses`: the
  gate's plugin-list read fault refuses the tender; it passed without a code
  change.

## Money review, second pass (same day)

- **H2 (fixed): the L1 fix broke comma-decimal locales.** It refused a
  comma followed by three digits everywhere. On a French, German or Turkish
  till in a three-decimal currency the till could then not read back its
  own prefills: `utCurrency.toMajor(3563)` is `3,563` and `parseMinor` of
  that was NaN (0 in the item price editor), and
  `LocalizeMajor(FormatMajorPlain(1250, 3), "fr")` is `1,250`, which
  `ParseMoneyMajor` and the field pattern refused. Tunisia (TND on a French
  till) is exactly this.
  Rule now, in `ParseMoneyMajorIn`, `MoneyPatternLocalIn` and
  `window.utCurrency.parseMinor`: a separator followed by exactly three
  digits is the decimal separator when it is the till locale's own and is
  refused when it is the other one (that locale's thousands form). One or
  two digits follow either separator, as before. Two-decimal and
  no-decimal currencies are unchanged.
  The handlers that read a field prefilled in the locale's separator pass
  the request's locale (item cost, modifier option price, tender "cash
  given", promotion amount, payment fee, voucher balance and top-up, plugin
  settings). `ParseMoneyMajor` without a locale keeps the dot rule and
  stays for values that are not shown in a locale's separator: percents, a
  plugin view's money field (prefilled with a plain dot), a stored value.
  Tests: a test per separator on the server
  (`TestParseMoneyMajorIn_ThreeDecimalsFollowTheLocale`,
  `TestMoneyPatternLocalIn_ThreeDecimals`); the round trip
  parse(prefill(x)) == x for fifteen locale tags plus every shipped locale
  and 0, 2 and 3 decimals, with the prefill also matched against the field
  pattern (`TestMoneyPrefill_RoundTripsInEveryLocale`); and the browser
  helper itself, cut out of `web/public/app.js` and run under node for both
  separators and 0, 2 and 3 decimals
  (`TestUtCurrency_BrowserParseFollowsTheLocaleAndRoundTrips`). That last
  test is skipped where node is not on PATH; whether the CI test jobs have
  node was not checked. No Playwright test drives a three-decimal till.
- **Refund gate read fault (test added)**:
  `TestRefund_ThreeDecimalGateReadFaultRefuses` (the gate returns the
  error, the handler answers 500, no plugin is asked, no return row; a
  two-decimal sale does not read the list). It passed without a code change.

## Money review, third pass (same day)

- **M (fixed): the plugin view's money field.** Its pattern followed the
  request's locale (the template binding from the second pass), but its
  prefill had a plain dot (`internal/pluginview/render.go`) and its reader
  the dot rule (`internal/pluginview/form.go`). On a Turkish or French till
  in a three-decimal currency the pattern refused the field's own prefill
  and the reader refused a typed `1,250`. Prefill, pattern and reader now
  all use the request's locale (`Prepare(locale)`,
  `DecodeForm(..., locale)`, `DecodePost(..., locale)`).
  `TestMoneyField_PrefillPatternAndReaderShareTheLocale` is the round trip
  for twelve locales and 0, 2 and 3 decimals;
  `TestDecodeForm_ThreeDecimalMoneyFollowsTheLocale` the typed cases. Both
  red first.
- **L (tests): one handler-level test per converted call site**: item cost,
  modifier option price, voucher balance, voucher top-up, cash given,
  promotion amount, payment fee, plugin settings (save and page), and the
  template binding (`TestFuncsFor_MoneyPatternLocalIsBoundToTheLocale`).
  Each posts with `?lang=tr` and `?lang=en` on a KWD till. Mutation check,
  run once by hand: with `""` passed in place of the locale at every call
  site, all of them fail. The item price itself is converted in the browser
  and posted as minor units, so it is covered by the node-run test, not by
  a handler test.
- **L (fixed): browser and server agree on the edges.** One table,
  `internal/httpx/testdata/money_edges.json`, read by both sides
  (`TestParseMoneyMajorIn_EdgesSharedWithTheBrowser`,
  `TestUtCurrency_BrowserAndServerAgreeOnTheEdges`).
  - The ceiling is 2^53-1 minor units on both sides
    (`httpx.MaxMoneyMinor`, `Number.MAX_SAFE_INTEGER`). Before, the server
    read `999999999999999,999` as 999999999999999999 and refused a 16-digit
    whole number the browser accepted (its limit was 15 whole digits).
  - A leading minus is refused on both sides unless the field allows one.
    `utCurrency.parseMinor` and `toMinor` take `signed` as a second
    argument; `inline-actions.js` passes it for a field whose pattern starts
    `-?` (the shift adjustment, the only signed money field). A Number
    passed to `parseMinor` is not held to this, as before.
- **CI.** The node-run tests now fail when `CI` is set and node is missing
  (they still skip on a developer machine). `actions/setup-node` was added
  to `test-heavy`, `pages-shuffle` and the release workflow's test job, and
  `scripts/ci/ci-heavy-tests_test.sh` checks the first two.
- The no-locale `MoneyPatternLocal` and `MoneyPatternLocalAttr` are gone:
  only the old template binding used them.
- Not done here: the two test gaps on the re-derive retry PR
  (`respondSettingsSyncPage`, the setup wizard message). That code is not
  on this branch; they need a branch cut after that PR is merged.

## Tests

Red first: the loader panicked on an offered three-decimal row; the plugin
tender in KWD completed a sale (200) before the gate existed.

Independent review: pending.
