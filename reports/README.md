# Report templates

Reports on the till are data, not code (ut-docs#7947). Each file in
`templates/` is one report. The till packs the folder into its build and adds
every report to **Reports → Reports library** when it starts. Adding a report
for a type of shop is adding a file: no Go change and no new screen.

## Add a report

1. Copy `templates/sales_by_staff.json` to `templates/<id>.json`. The file name
   must equal the `id`: lower-case letters, digits and `_`.
2. Fill in the fields:

| Field | Meaning |
|---|---|
| `id` | Stable id. Never reuse an id for a different report. |
| `version` | Start at 1. Raise it when you change the file, so tills that already have it take the new one. |
| `title`, `description` | What the shop sees (title up to 80 characters, description up to 300). |
| `plans` | `"all"` for every plan, the free Local plan included. Otherwise the lowest plan that may run it: `local`, `local_plus`, `shop`, `pro` or `chain`. |
| `shop_types` | `["all"]`, or the shop types the report is offered to, for example `["barber", "service"]`. |
| `catalogue_version` | The report catalogue the spec uses (`reportspec.CatalogueVersion`, now 1). |
| `spec` | The report itself: dataset, measures, group-by, period, sort, limit, chart. Only names from the catalogue in `reportspec/catalogue.go`. There is no SQL. |

3. Run `go test ./reports/`. The test reads every file through the same
   `Validate` the till and the cloud use. A file that fails it cannot ship.

## What the till does with a template

- It lists the report only when the shop type matches `shop_types`.
- It runs the report only on a plan at or above `plans`. Below that it shows
  "Needs plan X".
- A report whose dataset the till cannot read yet, or whose
  `catalogue_version` is newer than the till's, shows "Needs a till update" and
  never runs partly.
- The till reads every dataset of the catalogue from its own database,
  offline: the sales datasets from the same day rollups it uploads to the
  cloud, so a report shows the same figures on the till and in my.; `stock`
  from the stock on hand now. `go test ./reports/` fails for a template whose
  dataset the till cannot read.
- `sales_staff` reports show only on a till that uses the staff ("who did it")
  list.
- A run that would read too much (more than 250,000 facts, or more than five
  seconds of reading) is refused with "choose a shorter period". It is never
  answered in part.

## The standard reports

The files here whose `id` is also in `reportspec/builtin.json` are the standard
library the cloud offers in my. `TestTemplates_SameSpecAsCloudBuiltin` keeps
the two the same: change a standard report in both places, and raise the
file's `version`.

Paid shops will also receive reports from the cloud (their own from my., and
the ones we publish) without a till release. That path is built but switched
off until the cloud side ships.
