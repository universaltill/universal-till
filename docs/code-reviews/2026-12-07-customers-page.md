# Review: Customers page, slice 1 (ut-docs#7946)

- Branch: `7946-customers-page-v2` (universal-till)
- Card: universaltill/ut-docs#7946
- Author: Sonnet 5.5 (Dev, both rounds). Reviewer: Opus 5.5 (independent review, then a fresh re-verification of the fix round). Tester and UX: Opus 5.5, separate agents.

Pre-flight: card ACs, PR body, the full diff vs origin/main (minus regenerated PNGs), the tester, UX and review reports read; fix round re-verified item by item.

## What changed

- `/customers` (list, search by name or phone, 50 per page with Load more), `/customers/{id}` (contact details, visits from `sales` UNION `sales_archive` with lines and staff names, notes) and `POST /ui/customers/{id}/notes`.
- Every route is gated on `data_management` (the action that already guards customer PII with email), sends `Cache-Control: no-store`, and refuses a cross-site POST. Notes are writable on the main or a standalone till only (409 on an additional till); the audit row names the customer, never the text.
- `internal/data/customer_page_repo.go`: all SQL for the page. Migration 145 adds the archive indexes the history reads need (`sales_archive.customer_id`, `sale_lines_archive.sale_id`, `sale_links_archive.original_sale_id`; checksum pinned). A return made through the refund page carries no `customer_id`, so the history finds it through its `sale_links` row (live or archived) to one of the customer's sales.
- Menu: `/customers` tile (Order 1960, `data_management` predicate); the retail, cafe, market_stall and other shop templates put it under More (hospitality inherits that from cafe through `extends`; its own file is unchanged), service keeps it common.
- English keys with metadata, `customers` added to the `sale` area, the `data_management` permission text now names the new reach (its baseline line removed), help topic `customers`, README and `docs/data-model.md`.

## Deviation from the design

- The design's test 2 expected "zoe" to find "Zoë". `SearchFold` keeps accents on purpose (`search_fold.go`), so the test checks "zoë" and "ZOË" instead and the help topic says so.

## Findings and resolution

| # | Source | Sev | Finding | Resolution |
|---|---|---|---|---|
| R1 | Review | should-fix | Returns never carry `customer_id` (the refund path builds the return without it), so the history never showed a Return and the help said it did | `CustomerVisits` includes a return linked through `sale_links`/`sale_links_archive` to one of the customer's sales (live or archived); test uses returns with no `customer_id` and checks another customer's return stays out |
| R1b | Re-verify | should-fix | The R1 `OR id IN (…)` made the archive half scan `sales_archive` (its `id` is not a key): 42 ms at 300k archived sales | Migration 145 (unmerged) adds `idx_sales_archive_id`; checksum repinned; measured 3 ms |
| R2 | Review, Tester | should-fix | "Customer since" printed raw `YYYY-MM-DD HH:MM:SS` UTC (`date` parsed RFC3339 only) | `date` parses via `ParseStoredTime` like `datetime`; every caller checked; test fails without the fix |
| R3 | Review, Tester | should-fix | The `phone_e164` search branch was untested (disabling it stayed green) | `TestListCustomersPage_SearchPhoneE164Only`; fails with the branch disabled |
| R4 | Review, UX | should-fix | 409 on an additional till blanked the notes on screen | Stored notes re-read and shown; message starts "Not saved." |
| R5 | Review | nit | Invalid UTF-8 notes → 500 | `ErrCustomerNotesInvalid` → 400 with stored notes |
| R6–R10 | Review | nit | "accent-folded" comment wrong; borrowed `translations.search`; hard-coded 2000; unescaped form URL; record named the wrong branch/template | Comment fixed; `customers.search` key; `customers.notes.error.max_length` with `%d` (old key removed); `url.PathEscape`; record corrected |
| U1 | UX | should-fix | Empty list was a dead end | Says customers come from an import or sample data (verified: no till path creates one by hand); search hidden while empty |
| U2 | UX | should-fix | On-screen keyboard Enter submitted the notes | `data-osk-enter="newline"`, `dir="auto"` |
| U3 | UX | should-fix | Search lost after Back | `HX-Replace-Url` at offset 0, query escaped (as vouchers) |
| U4 | UX | should-fix | Receipt links 35×20 px | ≥ 44 px |
| U5 | UX | should-fix | Long unbroken name scrolled sideways at 360 px | `page-head-wrap`, `overflow-wrap:anywhere` |
| U6 | UX, Review | should-fix | "archive" icon reads as storage | New `user-round` glyph (`user` is taken by the PIN chip; `TestNoTwoNavDestinationsShareAnIcon`) |
| U7 | Tester | nit | Address/postcode not isolated in RTL | `<bdi>` |
| CI | CI | — | `webkit-phone` `page-zoom-2942.spec.ts:221` failed 3/3 on #2945, passed on #2949 with a byte-identical tree; /menu layout unchanged vs main | Known flake ut-docs#7680; evidence added there |
| O1 | UX | decision | Cashier logins can't read customer notes (`data_management` gate); no link from the basket customer | Owner decision card ut-docs#7965 |

Not fixed (nits, accepted): `COLLATE NOCASE` is ASCII-only for sort; the help screenshot shows the empty state (docs-shots seed has no customers); a return carrying its own customer B but linked to A's sale shows on both pages (sync-replay only); focus after Load more; `aria-live` on the whole table.

Tester: 4/4 ACs pass in a real driven run (Chromium, 1024×600 and 360×740, RTL); 10 of 11 revert mutations caught (the survivor is R3, now covered). Full gate green except two container-only guards (shellcheck not installed, catimport tags not fetched); CI covers both.
