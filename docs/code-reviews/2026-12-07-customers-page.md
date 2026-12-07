# Review: Customers page, slice 1 (ut-docs#7946)

- Branch: `7946-customers-page` (universal-till)
- Card: universaltill/ut-docs#7946
- Author: Sonnet 5.5 (Dev). Reviewer and Tester: pending (the pipeline fills the findings table below).

## What changed

- `/customers` (list, search by name or phone, 50 per page with Load more), `/customers/{id}` (contact details, visits from `sales` UNION `sales_archive` with lines and staff names, notes) and `POST /ui/customers/{id}/notes`.
- Every route is gated on `data_management` (the action that already guards customer PII with email), sends `Cache-Control: no-store`, and refuses a cross-site POST. Notes are writable on the main or a standalone till only (409 on an additional till); the audit row names the customer, never the text.
- `internal/data/customer_page_repo.go`: all SQL for the page. Migration 145 adds the two archive indexes the history reads need (checksum pinned).
- Menu: `/customers` tile (Order 1960, `data_management` predicate); the retail, cafe, hospitality, market_stall and other shop templates put it under More, service keeps it common.
- English keys with metadata, `customers` added to the `sale` area, the `data_management` permission text now names the new reach (its baseline line removed), help topic `customers`, README and `docs/data-model.md`.

## Deviation from the design

- The design's test 2 expected "zoe" to find "Zoë". `SearchFold` keeps accents on purpose (`search_fold.go`), so the test checks "zoë" and "ZOË" instead and the help topic says so.

## Findings and resolution

Pending Reviewer and Tester.
