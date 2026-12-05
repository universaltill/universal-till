# catimport — the shared catalogue parser

`github.com/universaltill/universal-till/catimport` reads catalogue exports
(generic CSV/XLSX with header synonyms — including a `Reorder level` /
`Low stock` / `Stock Alert Count` column for the low-stock threshold — plus the grandfathered Loyverse,
Square, SumUp and Shopify dialects) into neutral `ImportItem`s, and `ToRows`
turns a parsed file into ADR-0051 interchange rows. The till and ut-cloud
use this one copy (ADR-0164 §1, ut-docs#4525).

```go
res, err := catimport.Parse(r, currencyDecimals, barcode.Default().IDs(), false)
rows := catimport.ToRows(res) // []catimport.Row, money in minor units
```

- **Header claims:** `HeaderRow` reads a CSV's or workbook's header row
  (bounded; a ZIP is opened as a workbook only when the file is named
  `.xlsx`/`.xlsm`) and `HeadersClaim` matches it against a file-rows import
  plugin's declared `file_headers`, so the till and ut-cloud offer a file
  to the same plugin (ADR-0164 §2). `NeutralHeader` names the columns the
  standard importer reads in any file; a `file_headers` claim must include
  one that is not neutral.
- **Column mapping (ut-docs#4550):** `ParseMapped` / `ParseXLSXMapped`
  take a `Mapping` (neutral field → the file's header, `""` = don't read
  the field) for a **generic** file whose headers the synonyms don't know.
  `MappableFields` lists the fields; `ValidateMapping` checks a mapping
  against `HeaderRow`'s headers and answers a `*MappingError` with a
  stable `MappingIssue*` code. A mapped column feeds only its mapped
  field. A known export (Loyverse, Square, SumUp, Shopify) refuses a
  mapping (`not_generic`). A nil mapping is `Parse` / `ParseXLSX`.
- **Item tags (ADR-0245, ut-docs#7870):** a `tags` column (also `tag`,
  `labels`) holds an item's tags in one cell joined by `|`
  (`Summer sale|Gifts`); `ImportItem.Tags` and `Row.Tags` carry them. An
  import only ever ADDS tags: a blank cell or a file without the column
  states nothing. `catalogrules` owns the rules every side shares
  (`NormalizeTagLabel`, `TagKey`, `NormalizeTagSet`, `MergeTagSets`;
  20 tags an item, 40 runes a tag, 500 tags a shop; no `,` or `|`, no
  leading `ut:`). A refused tag is a `TagIssue` on the item and never
  blocks its row. A Shopify products file's own comma-separated `Tags`
  column is not read.
- **Item type (ADR-0051 amendment, ut-docs#7472):** `Row.ItemType`
  (`item_type`: `standard` or `gift_voucher`) lets a till-side plugin submit
  a gift voucher row; `ToRows` never emits one (a file-parsed voucher is
  skipped, as ut-cloud's file import has no gift-voucher apply).
- **Packages:** `catimport` (CSV/XLSX parsing, detection, `Row`/`ToRows`),
  `catimport/barcode` (the ADR-0059 symbology registry), and
  `catimport/catalogrules` (item types, the net-quantity rule, the tag
  rules, `CheckSingleLineName`; `catalogrules/namecases` is its shared case table),
  and `catimport/businessid` (ADR-0240: business type, legal name, VAT and
  company number rules from the embedded `rules.json`; `Validate`, `Complete`,
  `PlaceOfRegistration`, `Rules`; offline format and check-digit checks only).
- **Pure.** No database, no files, no network. It never imports a till
  package (`internal/...`): `scripts/ci/guard-catimport-module.sh`.
- **Few vendor formats.** A vendor's export is parsed by its
  `ut-plugin-import-<system>` plugin (ADR-0164 §2). The one built-in shape
  admitted since is Epos Now's products export (ADR-0168 §1), because a
  real export is in hand; a vendor with an API path or logic beyond a
  header map still goes through a plugin.
- **Smart import (ADR-0168, `smart.go`).** `DetectSource(headers)` names
  `eposnow` | `my-export` | `till-export` | a grandfathered format |
  `generic`; `DetectKind(headers)` says `products` | `stock` | `customers`,
  or refuses `mixed_kinds` / `unknown_kind` (naming the missing columns per
  kind), from EN + DE + TR aliases. `ParseProducts`, `ParseStock` and
  `ParseCustomers` refuse a file that is not their kind (`*KindError`,
  nothing partly imported) and return **row issues**
  `{row, code, severity, field, original, suggested?}` (ADR-0168 §3a): the
  suggestion is the default fix (unknown category -> create, duplicate
  barcode -> keep the first row only, missing SKU/barcode -> a generated
  value, bad number/boolean -> the parsed guess, unknown tax group -> the
  nearest known rate, over-long name -> shortened). The caller adds
  store-dependent alternatives. Epos Now customer and stock shapes are not
  built-in until a real header row exists; those files read through the
  generic aliases and the mapping.
- **The till's own importers stay in the till.** `.bkp` and gift-voucher
  balance import, and the placeholder icons, live in
  `internal/catimport`.

## Versions

- universal-till builds this tree through `replace … => ./catimport` in its
  `go.mod`. A `replace` is not transitive, so another module that imports
  both universal-till and catimport needs the same `replace`, or a tag.
- ut-cloud requires a tag, `catimport/vX.Y.Z`, with no `replace`. Its
  `manifest-contract-guard` job runs `scripts/ci/check-catimport-pin.sh`,
  which fails while `catimport/` has changed since the pinned tag. That
  job's checkout of universal-till needs `fetch-depth: 0` and
  `fetch-tags: true`: the check diffs the tag against `HEAD`, so a shallow
  or tagless clone can't run it.
- **`catimport/VERSION`** holds the version as one line, bare `X.Y.Z` (no
  `v`, no suffix). A PR that changes Go source, `go.mod` or `go.sum` here
  bumps it in the same PR: patch for a fix, minor for a new exported name,
  major for a break. README/`.md` edits need no bump.
  `scripts/ci/guard-catimport-version.sh` (CI `build` job) enforces it.
- **On merge,** `.github/workflows/catimport-tag.yml` creates the annotated
  tag `catimport/v<VERSION>` on the merge commit. Never push the tag by
  hand. If that run is red, read its error: fix it with a follow-up PR, or
  use "Run workflow" on `main` to retry (idempotent).
- **Then** bump ut-cloud's `require` to the new tag.

Tests: `cd catimport && go test ./...` (the root `go test ./...` doesn't
reach a nested module; CI runs both).
