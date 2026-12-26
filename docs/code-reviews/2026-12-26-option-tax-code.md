# A tax code on a modifier option

An option can carry a tax code that replaces the item's own when it is chosen, so the VAT of a drink changes with the
milk. ADR: ut-docs "A tax code on a modifier option" (Proposed). Migration 181. Planned release: 0.47.0.

## How it works

- `internal/pos/option_tax_code.go`: one rule for all four ways a line with options is built (sale screen, kiosk, phone
  order, pay-at-the-counter order), because they all go through `AddLineWithModifiersStaff`.
- One code among the chosen options: it replaces the line's code. Several different ones: the highest of their rates,
  worked out anew whenever the order type changes. An option without a code has no say.
- The tax plugin is unchanged: it is asked with the option's tax code instead of the item's.
- A parked sale carries the codes of its options. The line itself carries the dearest one, so a sale re-parked by an
  older till is not taxed lower.
- Refunds, receipts and the day report use the rate stored with the sale: no change was needed.

## Sync

- my. to till: `set_option_tax_codes`. It is its own message so that an older till refuses it instead of saving the
  group without the code. `save_modifier_group` never touches a code.
- Till to cloud: `tax_code_id` on each option of the `modifier_groups` report, "" for none.
- Cloud-managed catalogue: `options[].tax_code_cloud_id`; absent keeps, null clears. `ApplierVersion` 7 re-pulls once.
- Main till to additional tills: a column of `item_modifier_options`. Migration 181 clears `sync.pull_version`, so an
  additional till that updates before or after the main till fetches the codes.

## Switch

`entitlement.option_tax_codes`, default off, switches the field in the editor only. A stored code always applies and
always syncs: switching off must never lower a tax.

## Risks

- An older additional till charges the item's own code (it does not know the field). Update all tills first.
- An older main till ignores the field an updated additional till sends it.
- Two options with different codes can charge more tax than needed (never less). The editor and the help say so.
- A till that is not linked to the cloud never gets the switch, so its editor stays without the field.
- The migration guard is red until 180 is on main.

## Red first

- `oat, takeaway: rate = 700, want 1900; total 400 tax 26, want 400 and 64`
- `milk first: rate = 700, want 1900` (options that disagree)
- `oat takeaway: total 380 tax 25, want 380 and 61` (real plugin)
- phone order, counter order and kiosk: `want the option's tax code`
- directive: `before: reported <nil>, want an empty string`; editor: `switch off: 200, stored ""`
- The repository tests in `internal/data` were written after that code and were not seen red.

`TestOrderTypeTaxSwitching_ModifierInheritsParentRate` (ut-docs#1013) forbade any tax field on a chosen option. It is
narrowed to options without a code; that is the decision the ADR asks for.

Independent review: pending.
