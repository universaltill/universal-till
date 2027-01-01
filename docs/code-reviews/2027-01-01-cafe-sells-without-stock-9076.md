# Review notes: a new cafe sells without a stock record (ut-docs#9076)

Status: written by the author (Claude Opus 5.6). Independent review of f158abc45: FIX FIRST, two HIGH
findings, fixed in the follow-up commit (see "Review findings"). The fixes are not re-reviewed yet.

Problem: in a new shop of type "Cafe or takeaway counter" an item without a stock record was refused at
payment with "Not enough stock to complete this sale", and nothing said what to do.

What changed:
1. The cafe template seeds `pos.allow_negative_inventory=true`; hospitality inherits it. Same path as the
   service type (#7908): written once by the first shop-type choice, only when unset, and published to
   live state. Retail, market stall and other are unchanged.
2. Shop type defaults are looked up in this order: a cloud row edited by staff (version 2 and up), the
   value built into this release, and only for a type this till does not know the cloud's unedited row.
   An unedited cloud row (version 1) and a built-in value cached by an earlier release (version 0) are
   old copies of a till release, so they no longer beat the built-in value in a type change, review or
   reset.
3. The cloud defaults pull moves a running shop only on a row that staff edited. A removed row or an
   unedited one never switches it.
4. The refusal names the setting for a person with the `settings` permission and says "Ask a manager."
   to everyone else. It is the same notice in the basket, no popup. The self-order kiosk keeps its own
   customer text.
5. Help: Stock & inventory, Choose your shop type (also corrected: a type change does move unset values).

Existing shops: not switched by the update. An existing cafe with no value of its own sees the setting
under "Review recommended settings" on the Shop type card.

Review findings on f158abc45:
- HIGH, a cached unedited cloud row beat the built-in value in type change, review and reset: fixed (2).
- HIGH, removing the cloud row switched on an existing cafe: fixed (3), for a row of any version.
- LOW, the boot refresh of version 0 rows had no test for its version check: the refresh is removed, (2)
  makes it unnecessary; a test pins that a boot changes no cloud row.
- LOW, ar, fa and tr staff read the two new refusal texts in English: until they are translated, those
  languages show their own older text (key alias).
Decided by the coordinator: an existing cafe changed to restaurant by its owner takes the new value, with
undo; market stall stays as it is.

Tests (failed before the change): new shop per type through the real wizard; a real sale with no stock
record per type; type change and undo with an old cached table; cloud pull; refusal text per permission;
template content. Guards against regressions (passed before too): retail, market stall and other still
refuse; an existing cafe keeps its value; a value set from my. stays.

Golden: `preview_cafe_to_retail.html` gained one row (the stock setting goes back to off). Intended.

Known limits:
- A default that staff remove and then add again in admin starts at version 1, so tills that have the
  value built in ignore it until its next edit.
- WARNING: never correct the cloud's false for cafe or hospitality by editing the value in admin. A
  version 2 true is an instruction to running shops: it switches on existing cafes that have no value of
  their own, on every till without this change (0.50 and older) and on a till that already holds an
  edited false. Tills with this change need no correction, they use their built-in value.
- An edit in admin to exactly the built-in value can be missed after a remove and re-add, or when the shop
  still follows an older cloud value (`syncer.go`, `nv == before[k]`). Save another value first, then that one.
- Changed on purpose: removing an edited row no longer returns running shops to the built-in value. They
  keep what they have; to undo an edit, edit it back.
- Turning the setting off before the first shop-type choice writes no row, so the seed still applies
  (accepted in #7908).

Pre-flight: help updated; two new en.json keys; ADR-0190 amendment drafted, not in this repo; no manual
picture is expected to change, but guard-docs-shots reports the two edited English help topics
(choose-shop-type, inventory) as stale until `make docs-shots` has run.

Seen, not caused here: TestPersonalDisplay3438_NoOverridesByteIdentical is unstable when wizard tests run
in the same process (3 of 14 runs on plain main); only the staff language list differs.

Independent review: round 1 of f158abc45 FIX FIRST (two high findings: an unedited cloud row beat the new
value; a removed row switched existing cafes on). Round 2 of 87813b251 SHIP, one low finding, listed above
under known limits. The pictures were made again in the Linux container; none changed.

## Follow-up: market stall (owner decision, 2027-01-01)

Status: written by the author (Claude Opus 5.6), not independently reviewed yet.

A new market stall also starts with `pos.allow_negative_inventory=true`, seeded in the same way. This
replaces every sentence above that says market stall is unchanged or still refuses. Retail and other stay
off. An existing stall is never switched by an update. The stall template still shows the Stock card as
essential, so a stall that counts finds the setting. Tests: a new stall through the real wizard, a real
sale without a stock record, an existing stall keeps its value, template content.
