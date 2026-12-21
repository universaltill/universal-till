# Review: paid-shop data held in the cloud, till side (universal-till)

Date: 2026-12-17. Author: Claude (Sonnet 5.5) for the owner. Branch `feat/full-sync-my-till`, from `origin/main` `dee80c898`.
Governing decision: ADR-0273 (builds ADR-0255 classes 1, 3b and 6; ADR-0255 is Proposed, so every class ships dark behind a cloud feature switch).
This record is self-review by the author. An independent review is still owed before a PR (CLAUDE.md: review record; Tester and Reviewer are separate agents).

## 1. Sales journal (`internal/cloudsync/sales_journal.go`, `held_upload.go`, `internal/data/sales_journal_repo.go`, migration 162)

What it does: the main till uploads every sale, return and void (lines, payments, totals, cashier name, customer reference) to `POST /v1/stores/sales-journal` in batches of at most 100 rows / 200 KiB, oldest first, at most 20 batches per 5-minute round. The sales rows are the queue; `sales_journal_uploads` (sale_id, rev, content_hash, source_fp) records what the cloud accepted. A changed sale (void, customer attached, receipt number) is found by the source fingerprint and sent again at rev+1; an unchanged re-scan sends nothing.

Checked:
- Off the sale path: runs in Tick's primary-only block, never returns an error, never touches a sale write.
- Offline-safe: a failed round records nothing (test), a 232-sale back-fill goes in chunks after reconnect (test), batches stay within bounds (test).
- Allow-list: the row is mapped field by field (ADR-0155 section 3). `TestJournalSaleClassifiesEverySaleDetailField` fails when `data.SaleDetail` gains a field nobody classified; a test asserts a payment reference and a masked card number never reach the wire.
- Gate: only the main till calls it; the cloud answers 404 (switch off), 402 (plan) or 403 (not the designated main till): the class pauses for an hour, so a dark switch costs one request per hour.
- A sale the cloud refuses for good (4xx content error) is recorded and skipped, it does not block the sales behind it.
- Shop move (`enroll.MoveHooks.ResetUploadLedger`) clears the ledger, so the journal is owed to the new shop.

Not covered: sales already archived by "reset transactions" (`sales_archive`) are not uploaded (the live table is the source); the pending query scans `sales` against the ledger every round (a primary-key join, not measured on 100k sales).
Cloud mirror: `internal/cloudsync/cloudsync.go` is in `scripts/ci/cloud-mirror-files.txt` (id stock-receipt); the edit adds only the Tick call. PR text must link the ut-cloud PR that adds the endpoints.

## 2. Customers (`internal/cloudsync/customers_cloud.go`, `customer_directives.go`, `internal/data/customer_cloud_repo.go`, `internal/pages/cloud_customer_change.go`, migration 163)

What it does:
- Till to cloud: `customers.rev` / `sync_state` (already bumped by every hand-edit writer, migrations 152/153/155) are the queue. The main till sends each pending live customer whole (every `customers` column, its `customer_address` rows and visit notes; never id, rev, sync_state) to `POST /v1/stores/customers`, 100 rows / 200 KiB per call, and stamps `sent` only at the rev it sent (an edit made while the request was in flight stays pending; test). The import path (`CustomerImportRepo.SetFields`) now bumps rev/sync_state too, so an import edit of a held customer is sent again.
- Erasure: `EraseCustomer` deletes the row, so it now writes an id-and-time tombstone (`customer_cloud_tombstones`, migration 163) in the same transaction; erasures are sent first (`erased: true`) and then stamped. The tombstone holds no personal data (test).
- Cloud to till: `save_customer` (create/edit, HPKE-sealed to the main till's directive key, AAD bound to store, directive id, type "save_customer" and request id) and `erase_customer` (ids only). Main till only (`mainTillOnlyTypes`), applied through `CreateCustomer` / `UpdateCustomer` / `EraseCustomer` (same validation, duplicate rules, audit under "system"). `base_rev` makes a stale edit fail ("changed on the till since it was opened") with nothing written. Results carry customer id and new rev only; a test checks no customer value rides a result or error.
- Shop move clears the held state (`ResetCustomersCloud`).

Checked: a seal made for another directive, request or type (an import's seal) is refused; a satellite refuses; an invalid email is refused with the field name only.
Not covered / cut: my. can create and edit the general information (name, phone, email, offers tick) and give a new customer a first address; editing addresses and visit notes of an existing customer from my. is not a directive yet (they stay till-edited and travel up). Replica-born customers reach the main till by the existing LAN sync, not directly.
Privacy: personal data. No log line carries a customer value (the producer logs counts and ids; failures log the status error only). The cloud seals `fields` whole (ut-cloud side).

## 3. Promotions (`internal/cloudsync/promotions_cloud.go`, `promotion_directives.go`, `internal/data/promotions_cloud_repo.go`, `internal/pages/cloud_promotions.go`, migration 164)

What it does: the main till hashes every non-sample promotion each 2-minute round and sends the ones that differ from the ledger `promotions_cloud_uploads` (rev + content hash) to `POST /v1/stores/promotions`. From my., `save_promotion` (create or edit by code, with `is_active`) and `delete_promotion` (deactivate: a promotion is never hard-deleted, redemption history stays) are applied by the main till through the Promotions page's own repo calls and value rules (percent in basis points up to 100%, end date inclusive, a bound customer must exist). Main till only; audited under "system"; shop move clears the ledger.
Checked: unchanged rounds send nothing, an edit goes up at rev+1 (test); a failed round records nothing and a 404 pauses an hour (test); bad dates, an end before the start, an unknown customer, an unknown code on delete and a satellite are all refused (tests).
Wire difference from the contract: `deleted` is always false from a till (deactivation is `is_active:false`).
Not covered: a customer binding is sent as the till's customer id only; if customers are not held in the cloud the id means nothing there.

## Verification run (till worktree)
gofmt clean; `go build ./...`; `go vet` of cloudsync/data/pages; `go test` of `internal/cloudsync`, `internal/data`, `internal/enroll`, `internal/db` (shipped migrations, reimport manifest), and the new `internal/pages` tests. See the final report of the session for guard scripts and anything not run.
