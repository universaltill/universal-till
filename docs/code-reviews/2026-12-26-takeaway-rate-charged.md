# A takeaway rate typed on a tax code is charged

Date: 2026-12-26.

Reviewers: ad619dbce31664caa approved the code after d2557e2def21076f067b5cc13639a16bf0bb9c20 up to 99fa40303afc2b1dece0119848ea5f18a6c3e8c6 and read the one later commit up to ef4f7ae48853e46d81f6f123ffdea60bdfc4df73. a417dd10f0d999d01 reviewed the base d2557e2def21076f067b5cc13639a16bf0bb9c20 (its blocking findings are fixed in 99fa4030) and d95cacd62af82ddaf0b19fec07ce54b08f873705 (confirm button label).

**Open:** help pictures for en/tax-codes before the release. The ADR-0151 amendment 96cb6827ed78aac247cb14ddc405e2429c738fdd is Proposed and not accepted yet.

## The fault

The Tax codes screen and the cloud catalogue pull saved the takeaway rate only on the tax code (`tax_codes.takeaway_rate_basis_points`). ADR-0151 forbids core pricing to read that column; the tax plugin charges only its own setting `takeaway_rate_overrides`. So a manager who typed 19 % dine-in and 7 % takeaway went on charging 19 % on takeaway sales, without a hint.

## The change

- Typing a takeaway rate on the Tax codes screen writes the plugin's entry in the same transaction as the code (`internal/pages/takeaway_charge.go`). Clearing it removes the entry.
- One rule for every save that is not a typed takeaway rate (a pull, a new dine-in rate, a rename): the entry follows only if saved and charged rate were in step before. An entry equal to the old dine-in rate goes away with it instead of waking up as a rate nobody chose.
- The plugin is found by its `tax.rate.ask` hook and by an installed manifest that declares `takeaway_rate_overrides`, never by id or country (ADR-0129 section 2). The UK tax plugin holds the hook but switches rates its own way: core writes nothing to it and refuses nothing for it.
- Core pricing still does not read the column.

## Existing shops whose two values differ

Nothing changes by itself: not on update, not on a rename or on/off, not on a pull. The row shows both rates with two buttons: charge the saved rate (asks first), or keep the charged rate and write it to the code (no price changes).

Up to v0.46.2 an install, an enable and every update of the tax plugin added the saved takeaway rate for each code without an entry (ut-docs#1370). Proved on v0.46.2: a shop with 7 % saved and 19 % charged went to 7 % when it updated the plugin, with no hint and no audit row. Decided on 2026-12-26: only the first install may take the saved rates, and it shows them.

| What happens | Charged takeaway rate |
|---|---|
| First install in the shop | the saved rates; listed for 30 days on the plugins page and the Tax codes page, audit row `takeaway_rates_taken` |
| Update, rollback, off and on, reinstall | unchanged |
| Install on an additional till | unchanged; the main till's settings come by sync |
| Rate typed while the plugin is off | the typed rate, once the plugin is on |
| Import that matches an existing code | unchanged; the import result says so |
| Import or sample data that creates a code | the new code's own rate |
| New dine-in rate on a code in step | takeaway follows the code |

"First" is read from what installs leave behind: the plugin row was never updated, one version only in `plugin_catalog`, no removal and no earlier take-over in the audit log, and an empty map. In doubt nothing is taken. The two buttons send the rates they show; if either changed since, the till answers 409 and changes nothing.

A removal by a till before v0.47.0 counts too: it left a `plugin_uninstall` audit row (`TestTaxPlugin_EachRemovalTraceStopsTheTakeover`). A first install that fails halfway is undone as a removal, so the retry takes no rates; the Tax codes page shows the difference and a person picks.

Installing a version that is already in place does nothing and takes nothing (`MarketplaceInstallResult.AlreadyInstalled`). Before, a second click or a repeated message from the cloud could move the rate, but only while the till had not been restarted since that install: the list of installed versions is in memory (`TestTaxPlugin_NothingMovesTheRateOfAnOlderInstall`, red before the fix). After a restart, and every till upgrade restarts it, the install runs in full and takes nothing (`TestTaxPlugin_SameVersionAgainAfterARestart`).

**Found in the real cloud-to-till run (2026-12-27):** a plugin without `events:receive` (a file import before its permissions are given, or one withdrawn later) is never asked, so 19 % was charged on takeaway while the till and my. showed 7 % as charged. The rate switch now counts as on only when the plugin may be asked, and Settings shows the missing tax plugin notice (`TestTaxPlugin_WithoutItsPermissionShowsNoChargedRate`, red before the fix). Store and built-in installs give the permission themselves. Giving it later starts charging the plugin's rates, like switching it on.

A plugin that ships switched off takes nothing when it is switched on for the first time; the Tax codes page then shows the differences.

## Risks

- This changes the VAT charged on real sales, on purpose, but only after a person typed the rate or pressed the button. Every move writes an audit row (`takeaway_rate_charged`, from and to).
- 0 % takeaway: the plugin reads 0 as "no rate", so the screen refuses it while a rate switch is installed instead of saving a rate nobody is charged.
- Merge and replace of the plugin's map now share one transactional function; their own tests cover both.
- Past sales keep their stored rate.

## Tests

Real chain: tax-code screen, wasm tax plugin, scan handler (`takeaway_charge_test.go`). The four screen tests ran red before the change. The pull test was written after the change. The follow-up tests (`takeaway_activation_charge_test.go`) ran red first: update, rollback, off and on, cloud install, each with no entry, in step and not in step; reinstall; additional till; first install; import; sample data; stale button; dine-in change; deactivated code.

Sale test by a417dd10f0d999d01 on d95cacd62af82ddaf0b19fec07ce54b08f873705: passed. Real German tax plugin 0.16.5 built from ut-plugin-tax-de 7c986a6038ba0639151616993537f3c47b14fe3b; country DE, prices include tax, cash sales through the real handlers, checking the tax rate and tax amount stored on each sale line. Covered: no plugin; first install takes the saved 7 %; my. clears and sets it; refund of an older 7 % sale; rename; removal on the till screen; plugin update with saved and charged rates apart (the same plugin code published as 0.16.6); keep charged; an item moved to another code. Not covered: card or split payment, discounts, prices without tax. The test is a scratch test and is not in the repository.
