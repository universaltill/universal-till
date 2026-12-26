# A takeaway rate typed on a tax code is charged

Date: 2026-12-26. Independent review: pending.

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

**Known limit:** a plugin removed before this release left no trace of the removal. Installing the same version again then counts as a first install: it takes the saved rates and shows them. The same is true for a shop whose only install was removed with its settings.

A plugin that ships switched off takes nothing when it is switched on for the first time; the Tax codes page then shows the differences.

## Risks

- This changes the VAT charged on real sales, on purpose, but only after a person typed the rate or pressed the button. Every move writes an audit row (`takeaway_rate_charged`, from and to).
- 0 % takeaway: the plugin reads 0 as "no rate", so the screen refuses it while a rate switch is installed instead of saving a rate nobody is charged.
- Merge and replace of the plugin's map now share one transactional function; their own tests cover both.
- Past sales keep their stored rate.

## Tests

Real chain: tax-code screen, wasm tax plugin, scan handler (`takeaway_charge_test.go`). The four screen tests ran red before the change. The pull test was written after the change. The follow-up tests (`takeaway_activation_charge_test.go`) ran red first: update, rollback, off and on, cloud install, each with no entry, in step and not in step; reinstall; additional till; first install; import; sample data; stale button; dine-in change; deactivated code.
