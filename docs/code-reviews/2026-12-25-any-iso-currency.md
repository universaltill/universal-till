# Every ISO 4217 currency with 0 or 2 decimals (2026-12-25)

Branch `feat/any-iso-currency`. Reason: a shop that sells in Rwandan francs
could not use the till, because the currency came from a fixed list of
thirteen. The owner asked for every country, and for the list to be data.

## What changed

- `internal/httpx/currencies.json` is the currency table, embedded in the
  till. The registry in `internal/httpx/currency.go` is built from it at
  start. It holds the thirteen curated entries first (unchanged values), a
  curated RWF entry, then every other code of ISO 4217 list one.
- Source of the list: ISO 4217 "List one: Current currency & funds" as
  published by SIX, the ISO 4217 maintenance agency, `Pblshd="2026-09-17"`,
  downloaded 2026-12-25 from
  `https://www.six-group.com/dam/download/financial-information/data-center/iso-currrency/lists/list-one.xml`.
  The same file is `internal/httpx/testdata/iso4217-list-one.xml`;
  `TestCurrencyData_HoldsEveryActiveISOCode` holds the data file to it (178
  codes, name and exponent).
- Offered in the pickers: 150 currencies (13 curated, RWF, 136 generic). A
  generic entry has ISO's English name and exponent and is written with its
  code before the number (`KES 1,500.00`). No symbol was invented.
- Not offered, but kept in the table so an amount that arrives in that
  currency still formats with the right exponent: the six three-decimal
  currencies (BHD, JOD, KWD, LYD, OMR, TND), ten funds (BOV, CHE, CHW, CLF,
  COU, MXV, USN, UYI, UYW, XAD) and thirteen codes with no minor unit
  (metals, units of account, XTS, XXX).
- Deliberate differences from ISO, as before: IQD and AFN use 0 decimals
  (`iso_decimals` records ISO's 3 and 2); IRT is not an ISO code (`non_iso`).
- RWF: name "Rwandan Franc (FRw)", symbol "FRw", 0 decimals. Denominations
  are empty and marked UNVERIFIED: the National Bank of Rwanda's site
  (`https://www.bnr.rw`) answered HTTP 403 to automated reading on
  2026-12-25, so its list was not read at the source.
- Pickers: Settings > Currency shows two groups (common, all other) with a
  search field (`web/public/currency-picker.js`). The country step of
  first-run setup shows the same currencies as tiles (see "After the browser
  suite" below). The setup picker writes the same hidden `currency` field the
  country tiles write and sets `currency_touched`.
- `POST /api/settings/save` and the raw settings table refuse a currency
  code the till does not offer (400). Before, any text was stored and then
  written with a guessed two decimals.
- Shift close: the per-note count grid (and its `count_protocol` field) is
  rendered only for a currency that has a denominations list. The counted
  total field is unchanged and required. `Denominations` has no other user
  in the code (no quick-cash buttons or cash rounding read it).
- Two displays that wrote a fixed two decimals now use the shop currency:
  the voucher-scan toast (`internal/pages/pos_api.go`) and the amount column
  of the promotions list (`internal/pages/promotions_page.go`).

## After the money review (same day)

- **An upgraded till keeps its decimals.** Earlier builds accepted any text
  as `store.currency` and wrote an unknown code with two decimals. Fifteen
  such codes now have no decimals in the data file (BIF, CLP, DJF, GNF, ISK,
  KMF, KRW, PYG, RWF, UGX, VND, VUV, XAF, XOF, XPF; `legacy_decimals: 2` in
  the file). A till that already sold under one would have shown every
  stored amount a hundred times larger. The decimals a till uses for its
  currency are now decided once and stored in the settings key
  `store.currency_decimals_in_force` as `CODE:N`
  (`internal/pages/currency_decimals_in_force.go`):
  - a currency save (Settings card, raw settings table, setup, import
    confirmation, adoption from the shop account) stores the file's decimals;
  - at start, a stored decision for the till's currency is used as it is;
  - at start, a decision stored for another code means the currency was
    changed since: the file's decimals;
  - at start with no decision at all (first start of this build): the
    earlier two decimals and the old code prefix (`RWF 1,500.00`) when the
    till has a completed or voided sale, the file's otherwise.
  On a read or write fault the till shows the earlier decimals for that run
  and decides again at the next start.
- The loader refuses an unknown key in `currencies.json` and an offered row
  with more than two decimals.
- Each row carries ISO's country and entity names; the picker's search reads
  them (`data-countries`), so "Rwanda" finds RWF.

## After the second money review (same day)

- **A fault never changes the decimals in force.** Once a decision is
  published in the process, a settings read or write fault keeps it (the
  re-derive after a pull, a cloud directive or the write-through endpoint ran
  the fault path, which fell back to two decimals). At start, with nothing
  published, the read is tried four times and then the till refuses to start
  with a message naming the currency. It never falls back to the earlier
  decimals and never guesses.
- **Saving the same currency again on a shop that keeps earlier decimals is
  refused** (409 with a message, on the currency card and the raw settings
  table). The start log line that invited the re-save is gone. A different
  currency is a new choice and takes the file's decimals, as before. There is
  no screen yet to move such a shop to the standard decimals.
- **The record is shop-wide**, as its `store.` prefix makes it
  (`internal/data/sync_admin_repo.go`, the shop-wide key families): the
  comments now say so. The main till decides. Sales of an additional till are
  replayed into the main till's own `sales` table (`applyJournalWith`), so
  `HasCompletedSales` on a main till that never sells counts them
  (`TestCurrencyDecimalsInForce_MainTillCountsAdditionalTillSales`). A pull
  that leaves no row keeps the decision in force and writes the row again.
- Risk left: an additional till whose sales have never reached the main till
  (never synced) is not counted by the main till. Such a till receives the
  main till's record. The refusal of a pulled change of decimals on an
  additional till with its own sales was not built, because mirrored sales
  can be counted.

## Embedded file or database table

Embedded file. The list is the same for every shop and changes only when ISO
amends it; a till learns of a change through a new build either way. A table
would add a migration, a replica copy and a backup of data that holds
nothing of the shop. What is the shop's own (the chosen code, `store.currency`,
and `store.currency_display`) is already in the settings table.

## Two-decimal assumptions searched for

Search: `/ 100`, `* 100`, `%.2f`, `%02d`, `toFixed(2)`, `Math.round(..100)`
outside `currency.go`, in `internal/`, `cmd/`, `web/public/*.js`, `web/ui/`.

- Fixed: `internal/pages/pos_api.go` voucher-scan toast
  (`money.FromMinor(..).String()`).
- Fixed: `internal/pages/promotions_page.go` list amount
  (`money.FromMinor(..).Format()`).
- Not fixed: `internal/money/money.go` `Money.Format` / `String` always
  write two decimals. No other user-facing caller was found after the two
  fixes; log lines may still print through it.
- Not money (percent, basis points, stock quantity, clock): `httpx.go:108`,
  `eod_api.go:243`, `promotions_page.go:360`, `settings_page.go:671`,
  `taxrate.go:27`, `pos_repo.go:569`, `pos/sales.go:1013`, `sync_sales.go:922`,
  `sync_shrinkage_stock.go:170,174`, `basket.html:396`, `inventory.html:451`,
  `index.html:975`, and the `%02d` clock formats.
- Sale journal (`internal/cloudsync/sales_journal.go`): carries the ISO code
  and minor units per sale, no exponent per row. The sync heartbeat carries
  `currency` and `currency_decimals` (`internal/pages/cloudsync_wire.go`).

## Tests

- New: `internal/httpx/currency_iso_test.go`,
  `internal/pages/settings_currency_iso_test.go`,
  `internal/pages/currency_iso_pages_test.go`,
  `internal/pages/currency_rwf_e2e_test.go` (one RWF sale: price entry, 18 %
  tax included, total, cash change, stored sale, receipt text, print format),
  `internal/cloudsync/sales_journal_rwf_test.go`.
- Changed: `TestCurrencyRegistry_DenominationsPresentAndDescending` (only the
  thirteen first entries must have a list), the voucher toast expectation.

## Risks for the reviewer

- Money: 136 currencies are newly selectable. The formatting path is the one
  JPY, IRR and GBP already use; the RWF sale test passed without a code
  change in that path.
- Card payments: the till sends the sale's ISO code to a payment plugin in
  the authorize payload (`"currency"`, `internal/pages/pos_api.go`, the
  ut-docs#5033 block). A plugin manifest has no field that lists the
  currencies a plugin supports, so the till cannot refuse before the request
  reaches the plugin; refusing an unsupported currency is each plugin's own
  duty today. No such gate was built in this change, and no card plugin was
  tested for it.
- The search script takes non-matching options out of the list and puts them
  back. It was not driven in a browser or on a touch screen in this change.
- The import page's currency confirmation select now has 150 flat options
  without a search field.
- No personal data, sign-in or public page is touched.

## Not done

- Three-decimal currencies (not offered).
- RWF denominations (unverified).
- The shop's own symbol, custom non-ISO currencies, other repos.
- Help screenshots (`make docs-shots`), browser tests, lint and the full
  `go test ./...` were not run locally; CI is the gate.
- Release note `web/release-notes/en/v0.45.1.md` is added (English only, as
  for v0.45.0).
- Translations of the new help section and locale keys (Weblate).

## After the browser suite

The first push put a native drop-down list with the search into the setup
wizard. The browser suite refused it, rightly: `e2e/tests/login.spec.ts`
("country and shop-type steps are touch tile pickers, not native selects")
holds the rule that the wizard has no native drop-down except the language
one, because a drop-down was hard to use on the touchscreen the till ships
on. The spec was right and the picker was changed:

- The wizard's currencies are tiles in a radio group (the country tiles'
  markup and keyboard handling). The chosen currency's tile is the only one
  shown; typing in the search shows the tiles whose code, name or ISO country
  name match; a tap chooses and sets `currency_touched`. The group has one
  tab stop (the chosen tile, else the first match). A line says when
  nothing matches.
- `web/public/currency-picker.js` serves Settings only; its `set` function,
  which only the wizard used, is removed.
- Four checks in `login.spec.ts` took every tile (or every tab stop) of the
  country step to mean the country tiles; they now look inside the country
  grid, and the tab-stop check also covers the currency grid. The first-run keyboard spec
  took "the search box of step 2" and now names the country search and the
  currency search, and checks the till's own keyboard on both.
- Tests first: `TestSetupWizard_AnyOfferedISOCurrency` (tiles present, one
  native drop-down in the whole wizard) and the tile-picker spec (search by
  country, tap, hidden fields, nothing-found line, a country tile sets the
  currency again).

Independent review: pending.
