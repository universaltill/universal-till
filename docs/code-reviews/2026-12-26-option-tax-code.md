# A tax code on a modifier option

An option can carry a tax code. The line is charged the highest rate among the item's code and those of the chosen
options, so the VAT of a drink changes with the milk and is never less than the item's. ADR-0294 (Accepted 2026-12-27). Migration 181 on this branch, renumbered at the join. Planned release: 0.47.0.

## How it works

- `internal/pos/option_tax_code.go`: one rule for all four ways a line with options is built (sale screen, kiosk, phone
  order, pay-at-the-counter order), because they all go through `AddLineWithModifiersStaff`.
- The highest rate among the item's code (the shop's default rate when it has none) and the chosen options' codes, worked
  out anew whenever the order type changes. An option without a code has no say; without any, the old path runs.
- The tax plugin is unchanged: it is asked once per tax code. The line is blocked when any of them is.
- `BasketLine.ItemTax` keeps the item's own code while an option's is the line's, also in a parked sale. The line itself
  carries the dearest one, so a sale re-parked by an older till is not taxed lower.
- Refunds, receipts and the day report use the rate stored with the sale. The refund page and the sale page now show the
  chosen options, so two drinks at the same price with different tax can be told apart.

## Sync

- my. to till: `set_option_tax_codes`. It is its own message so that an older till refuses it instead of saving the
  group without the code. `save_modifier_group` never touches a code.
- Till to cloud: `tax_code_id` on each option of the `modifier_groups` report, "" for none.
- Cloud-managed catalogue: `options[].tax_code_cloud_id`; absent keeps, null clears. `ApplierVersion` 7 re-pulls once.
- Main till to additional tills: a column of `item_modifier_options`. Migration 181 clears `sync.pull_version`, so an
  additional till that updates before or after the main till fetches the codes.

## Old additional tills

- No option gets a new code while an enrolled till does not report `tax.option_code.v1` on its ping, or has not been
  heard from for 30 days. The editor and `set_option_tax_codes` refuse and name the tills. Taking a code off always works.
- A silent till can be confirmed as no longer used (`till_capabilities.unused_at`, or `unused_devices` from my.). That ends
  when it is heard from again. A till in use cannot be confirmed away.
- Lasting warning on the Modifiers and Tills pages, and a row that cannot be dismissed in the notification centre (that
  centre is switched off by default). It is not in the status bar of the sale screen.

## Rate example before saving (27 December, ADR-0294 section 8)

`GET /api/catalog/option-tax-example` answers a line under each option form: one active item with a price that uses the
group (linked directly, else through a category), its price with the option, and for dine in and takeaway the rate and the
tax with and without the option. The rates come from `pos.Service.OptionTaxExample`, the function that charges a sale, with
the real plugin. It never says a rate is right. The check-in report carries the item as `tax_example` in each modifier
group, only while the switch is on, so my. shows the same. The report also carries
`with_code`: for each active tax code, up to 30 in the list's own order, the rates the till would charge for that item with
that code, asked with the item itself. my. shows these and calculates nothing, because a tax plugin can raise the dine-in
rate too. A code left out (over the limit, out of time, no answer) shows "not sent yet" in my.
Red first: `option_tax_example_test.go:66: example: 404 404 page not found`.

Second review, first round (15043e80, not approved): the example could be an item that opted out of the group. Fixed, red
first: `through the category: {ItemID:i-out Name:A opted out ...}`. A tax plugin that keeps failing could hold up a
check-in: the examples now stop asking after 2 seconds in total, and a group left out has no example until the next
check-in. The example covers one option only; another chosen option can raise the rate further, as the help says. The German
help was read by a second reader for language only. Approved (code only) at
6e922fa6.

After that approval, one small commit: the groups are asked for in one order, so a slow tax plugin leaves out the same ones
every time and the report does not change by itself; tests for an unknown tax code, for a plugin that gives no answer (page
and report), for a shop without the switch, and for an item that opted out of another group. Red first: `asked in the order
[ex-24 ex-24 ex-32 ...]`. Each of the other tests fails when its condition is taken out. Quick review of this commit: pending.

## Migration number

181 is in two places: the file name `internal/db/migrations/181_option_tax_code.sql` (and its first comment line) and the
key of its checksum in `internal/db/shipped_migrations_test.go`. The checksum itself does not change with the number.

Decision for the join (27 December): the migration order guard allows no gap, so the fiskaltrust branch takes 180 to 182
and goes first. This migration takes the next free number at the join, 183 as it looks now, also in 0.47.0. The file
stays 181 on this branch until then; the rename is part of the join, and the migration guards run again after it.

## Switch

`entitlement.option_tax_codes`, default off, switches the field in the editor only. A stored code always applies and
always syncs: switching off must never lower a tax.

## Risks

- The catalogue feed can set a code without the old till check; the lasting warning then shows. The cloud sends no
  option groups in the feed today.
- An older additional till that joins after codes were set charges the item's own code; the warning says so.
- An additional till that was updated but has not pinged yet still blocks for a few seconds.
- An older main till ignores the field an updated additional till sends it.
- A cheaper code on an option has no effect. The editor and the help say which way round to set it.
- A till that is not linked to the cloud never gets the switch, so its editor stays without the field.
- The migration order guard is red on this branch until the migration is renumbered at the join: see above.

## Red first

- `oat, takeaway: rate = 700, want 1900; total 400 tax 26, want 400 and 64`
- `milk first: rate = 700, want 1900` (options that disagree)
- `oat takeaway: total 380 tax 25, want 380 and 61` (real plugin)
- phone order, counter order and kiosk: `want the option's tax code`
- directive: `before: reported <nil>, want an empty string`; editor: `switch off: 200, stored ""`
- item's own code: `item 19, option 7: rate = 700, want 1900`; after the order type changes `rate = 500, want 1900`
- old tills: `two old tills: 200, stored "tx-oat"`; directive `two old tills: <nil>`; `warning rows = []`
- a till that joined a minute ago counted as silent: `Joining;silent;`
- review: `item_modifier_options (position 42) comes before its parent tax_codes (position 140)`; starter code only an
  option uses `active:false`; feed with a code that is off: `tax codes "-,-"`, the group was refused whole
- review: `route "POST /api/catalog/option-tax-unused-till" is on neither demoAllowedRoutes nor demoDeniedRoutes`
- review: `each row must name its option` (refund page), `the row must name the chosen option` (sale page)
- The first repository tests in `internal/data` were written after that code and were not seen red.

`TestOrderTypeTaxSwitching_ModifierInheritsParentRate` (ut-docs#1013) forbade any tax field on a chosen option. It is
narrowed to options without a code; that is the decision the ADR asks for.

## Local run (2026-12-26)

Cloud, my. and till built from these branches merged with the online VAT branches, with the real German tax plugin 0.16.4
(no signing keys: the receipts say they are not signed). The code of the oat option was set in my. and arrived on the
till. Flat white, price with the tax inside:

- takeaway: cow's milk 4.00 tax 0.26 (7 %), oat 4.50 tax 0.72 (19 %); on the premises both 19 % (0.64 and 0.72)
- refunds of both takeaway drinks gave back 0.26 and 0.72
- day report: 7 % gross 12.00 tax 0.78, 19 % gross 13.00 tax 2.08, equal to the receipts added by hand
- a joined till with version 0.46.2: my. shows the banner and refuses a new code (409, names the till). A till built
  without this change cannot open the main till's data after joining; the main till warned about it.

Found in the review of the join (a1d5f59c21a617b94): "Remove sample data" failed as a whole when only an option still used
the sample tax code. Both removal scripts keep the code now. Red first: `FOREIGN KEY constraint failed (787)`, on a new
till and on one that has traded.

Not run: cloud-managed catalogue live, a sale on the second till, a kiosk or phone order in the browser (tests only).

Independent review: pending.
