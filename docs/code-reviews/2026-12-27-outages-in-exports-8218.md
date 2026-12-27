# Outages in the exports (ut-docs#8218)

**Independent review: approved by ad3a97d81f805be1e at bc91e678a620559cfc4df0529471279ab4b6c93a.**

## What changed
- `export.requested.ask`: each sale says `not_signed_reason` and `signing_outage_id`; a new list `signing_outages` holds every outage that overlaps the days. `not_signed` is unchanged. Gated like the sales.
- The till's own export: the JSON download lists the outages (`unsigned_sales.v2`), and a new CSV download holds them alone, because an outage may have no unsigned sale. The CSV of the sales is unchanged.
- A sent batch is unchanged (`unsigned_sales.v1`). Nothing is sent anywhere new.
- No migration, no setting.

## Risks
- A strict reader of the JSON download sees a new version and a new list.
- The export payload uses UTC days, as its sales do; the till's own download uses the shop's local days, as its sales do.
- `not_signed_reason` is a code of the till, not an official one.

## Tests
Seen failing first, then passing: reason and outage per kind of gap, outages before, across, inside, still open and after the days, open bounds, the wire form, both downloads, the audit row, a cashier gets nothing.
