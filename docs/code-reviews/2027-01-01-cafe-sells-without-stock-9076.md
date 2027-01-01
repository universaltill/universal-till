# Review notes: a new cafe sells without a stock record (ut-docs#9076)

Status: written by the author (Claude Opus 5.6). NOT independently reviewed yet.

Problem: in a new shop of type "Cafe or takeaway counter" an item without a stock record was refused at
payment with "Not enough stock to complete this sale", and nothing said what to do.

What changed:
1. The cafe template seeds `pos.allow_negative_inventory=true`; hospitality inherits it. Same path as the
   service type (#7908): written once by the first shop-type choice, only when unset, and published to
   live state. Retail, market stall and other are unchanged.
2. `SeedShopTypeDefaults` refreshes the built-in (version 0) rows of `shop_type_default` at boot. Before,
   a row cached by an earlier release stayed for ever and beat the new template in a shop type change.
   Cloud rows are not touched, and no running shop's own setting is written.
3. The cloud defaults pull no longer moves a running shop on an unedited cloud row (version 1, the
   cloud's copy of an earlier matrix). Without this a new cafe was switched back to refusing sales at its
   first pull. Staff edits (version 2 and up) still reach a shop with no value of its own.
4. The refusal names the setting for a person with the `settings` permission and says "Ask a manager."
   to everyone else. It is the same notice in the basket, no popup. The self-order kiosk keeps its own
   customer text.
5. Help: Stock & inventory, Choose your shop type (also corrected: a type change does move unset values).

Existing shops: not switched by the update. An existing cafe with no value of its own sees the setting
under "Review recommended settings" on the Shop type card.

Tests (failed before the change): new shop per type through the real wizard; a real sale with no stock
record per type; type change and undo with an old cached table; cloud pull; refusal text per permission;
template content. Guards against regressions (passed before too): retail, market stall and other still
refuse; an existing cafe keeps its value; a value set from my. stays.

Golden: `preview_cafe_to_retail.html` gained one row (the stock setting goes back to off). Intended.

Known limits:
- A default that staff remove and then add again in admin starts at version 1, so it reaches running
  shops only after its next edit.
- The cloud's stored cafe and hospitality values are still false. On a till that reads them, a later
  type CHANGE to cafe takes that false until the cloud's value is corrected.
- Turning the setting off before the first shop-type choice writes no row, so the seed still applies
  (accepted in #7908).

Pre-flight: help updated; two new en.json keys; ADR-0190 amendment drafted, not in this repo; no manual
picture is expected to change, but guard-docs-shots reports the two edited English help topics
(choose-shop-type, inventory) as stale until `make docs-shots` has run.

Seen, not caused here: TestPersonalDisplay3438_NoOverridesByteIdentical is unstable when wizard tests run
in the same process (3 of 14 runs on plain main); only the staff language list differs.
