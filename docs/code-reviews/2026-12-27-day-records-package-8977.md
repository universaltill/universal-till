# Review: the till sends one package of records per sales day, off (2026-12-27)

ut-docs#8977, ADR-0296. The till sends nothing until the cloud says that it takes the
packages, and the cloud's switch is off.

## What changed

- `internal/dayrecords` builds a ZIP of CSV tables with checksums. The same records
  give the same bytes, so an unchanged day is not sent twice.
- `internal/cloudsync/day_records.go` sends finished days from the main till, ten per
  round. A refused day does not hold back the days after it.
- `unsigned_sales.csv` names the sales made without a signature. The provider's own
  export does not have them.

## Choices

- **Columns are a fixed list.** A new column stays on the till until someone lists it.
  No names of customers or staff, no notes, no card slip text, no practice sales.
- **A day with fewer sales than before is not sent**, so a data loss on the till never
  becomes the newest version in the archive.
- **Migration 185** is promised to this branch; 184 belongs to another one that merges first.

## Found by the tests

- The migration failed when an old database was opened twice: now it can be replayed.
- A till whose signer never answered was not archived at all: now it is.

## Checks

Every new test was seen failing first. Independent review: approved by a0b40dbe57c7faec2 at `44aec2a209e530f273eca2067ee025501966b7a5` (code only, switched off). One low
point stays open: a day closing that starts during a running download is not measured. Not run on a real till or against a real cloud.
