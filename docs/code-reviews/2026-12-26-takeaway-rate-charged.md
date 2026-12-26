# A takeaway rate typed on a tax code is charged

Date: 2026-12-26. Independent review: pending.

## The fault

The Tax codes screen and the cloud catalogue pull saved the takeaway rate only on the tax code (`tax_codes.takeaway_rate_basis_points`). ADR-0151 forbids core pricing to read that column; the tax plugin charges only its own setting `takeaway_rate_overrides`. So a manager who typed 19 % dine-in and 7 % takeaway went on charging 19 % on takeaway sales, without a hint.

## The change

- Typing a takeaway rate on the Tax codes screen writes the plugin's entry in the same transaction as the code (`internal/pages/takeaway_charge.go`). Clearing it removes the entry.
- A rate pulled with the cloud catalogue moves the entry only while the entry was the code's previous rate.
- The plugin is found by its `tax.rate.ask` hook, never by id or country (ADR-0129 section 2).
- Core pricing still does not read the column.

## Existing shops whose two values differ

Nothing changes by itself: not on update, not on a rename or on/off, not on a pull. The row shows both rates with two buttons: charge the saved rate (asks first), or keep the charged rate and write it to the code (no price changes).

Exception that existed before and is not changed here: installing, enabling or upgrading the tax plugin adds the saved takeaway rate for a code that has no entry yet (product decision of 2026-09-01, ut-docs#1370). A shop that typed 7 % and is charged 19 % therefore moves to 7 % at its next plugin upgrade.

## Risks

- This changes the VAT charged on real sales, on purpose, but only after a person typed the rate or pressed the button. Every move writes an audit row (`takeaway_rate_charged`, from and to).
- 0 % takeaway: the plugin reads 0 as "no rate", so the screen refuses it while a rate switch is installed instead of saving a rate nobody is charged.
- Merge and replace of the plugin's map now share one transactional function; their own tests cover both.
- Past sales keep their stored rate.

## Tests

Real chain: tax-code screen, wasm tax plugin, scan handler (`takeaway_charge_test.go`). The four screen tests ran red before the change. The pull test was written after the change.
