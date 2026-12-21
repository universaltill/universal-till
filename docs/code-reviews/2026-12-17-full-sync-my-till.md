# Review: paid-shop data held in the cloud, till side (universal-till)

Date: 2026-12-17. Author: Claude (Sonnet 5.5) for the owner. Branch `feat/full-sync-my-till`, from `origin/main` `dee80c898`.
Governing decision: ADR-0276 (builds ADR-0255 classes 1, 3b and 6; ADR-0255 is Proposed, so every class ships dark behind a cloud feature switch).
Sections 1-3 are the author's self-review (2026-12-17). Section 4 is the ship review of 2026-12-21 (branch `feat/full-sync-my-till-1220`).

## 1. Sales journal (`internal/cloudsync/sales_journal.go`, `held_upload.go`, `internal/data/sales_journal_repo.go`, migration 164)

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

## 2. Customers (`internal/cloudsync/customers_cloud.go`, `customer_directives.go`, `internal/data/customer_cloud_repo.go`, `internal/pages/cloud_customer_change.go`, migration 165)

What it does:
- Till to cloud: `customers.rev` / `sync_state` (already bumped by every hand-edit writer, migrations 152/153/155) are the queue. The main till sends each pending live customer whole (every `customers` column, its `customer_address` rows and visit notes; never id, rev, sync_state) to `POST /v1/stores/customers`, 100 rows / 200 KiB per call, and stamps `sent` only at the rev it sent (an edit made while the request was in flight stays pending; test). The import path (`CustomerImportRepo.SetFields`) now bumps rev/sync_state too, so an import edit of a held customer is sent again.
- Erasure: `EraseCustomer` deletes the row, so it now writes an id-and-time tombstone (`customer_cloud_tombstones`, migration 165) in the same transaction; erasures are sent first (`erased: true`) and then stamped. The tombstone holds no personal data (test).
- Cloud to till: `save_customer` (create/edit, HPKE-sealed to the main till's directive key, AAD bound to store, directive id, type "save_customer" and request id) and `erase_customer` (ids only). Main till only (`mainTillOnlyTypes`), applied through `CreateCustomer` / `UpdateCustomer` / `EraseCustomer` (same validation, duplicate rules, audit under "system"). `base_rev` makes a stale edit fail ("changed on the till since it was opened") with nothing written. Results carry customer id and new rev only; a test checks no customer value rides a result or error.
- Shop move clears the held state (`ResetCustomersCloud`).

Checked: a seal made for another directive, request or type (an import's seal) is refused; a satellite refuses; an invalid email is refused with the field name only.
Not covered / cut: my. can create and edit the general information (name, phone, email, offers tick) and give a new customer a first address; editing addresses and visit notes of an existing customer from my. is not a directive yet (they stay till-edited and travel up). Replica-born customers reach the main till by the existing LAN sync, not directly.
Privacy: personal data. No log line carries a customer value (the producer logs counts and ids; failures log the status error only). The cloud seals `fields` whole (ut-cloud side).

## 3. Promotions (`internal/cloudsync/promotions_cloud.go`, `promotion_directives.go`, `internal/data/promotions_cloud_repo.go`, `internal/pages/cloud_promotions.go`, migration 166)

What it does: the main till hashes every non-sample promotion each 2-minute round and sends the ones that differ from the ledger `promotions_cloud_uploads` (rev + content hash) to `POST /v1/stores/promotions`. From my., `save_promotion` (create or edit by code, with `is_active`) and `delete_promotion` (deactivate: a promotion is never hard-deleted, redemption history stays) are applied by the main till through the Promotions page's own repo calls and value rules (percent in basis points up to 100%, end date inclusive, a bound customer must exist). Main till only; audited under "system"; shop move clears the ledger.
Checked: unchanged rounds send nothing, an edit goes up at rev+1 (test); a failed round records nothing and a 404 pauses an hour (test); bad dates, an end before the start, an unknown customer, an unknown code on delete and a satellite are all refused (tests).
Wire difference from the contract: `deleted` is always false from a till (deactivation is `is_active:false`).
Not covered: a customer binding is sent as the till's customer id only; if customers are not held in the cloud the id means nothing there.

## Verification run (till worktree)
gofmt clean; `go build ./...`; `go vet` of cloudsync/data/pages; `go test` of `internal/cloudsync`, `internal/data`, `internal/enroll`, `internal/db` (shipped migrations, reimport manifest), and the new `internal/pages` tests. See the final report of the session for guard scripts and anything not run.

## 4. Ship review, 2026-12-21 (`feat/full-sync-my-till-1220`)

Brought in with `git merge --no-ff 830cb5159` onto `origin/main` `7ce900a3d`, then fixed on top.

Changes made while shipping:
- Migrations renumbered past main's highest, contiguous with no gap (the runner skips versions at or below the highest applied and refuses to boot on a late lower one); the final numbers are set by the last merge of origin/main before this lands. Pinned in `shipped_migrations_test.go`; `reimport_manifest.go` and the sync-admin table list carry every new table.
- ADR-0273 and ADR-0275 are taken by other decisions; the held-shop-data ADR ships as ADR-0276. Every reference updated (the merged commits' messages still say ADR-0273; they cannot be rewritten without dropping the merge).
- BLOCKING (privacy, fixed): "dark" relied only on the cloud answering 404/402/403, but each round's first request already carried up to 100 rows, so customers (personal data), sales and promotions left the till while the switch was off. Now every round that has something to send starts with an empty probe batch (`{"store_id":..,"rows":[]}`) and reads and sends rows only after the cloud accepted it; a round with nothing pending sends nothing. A 402/403/404 or a refused probe (400/413/422) pauses the class for an hour. Tests `TestHeldUploads_NoRowLeavesTheTillWhileTheCloudSwitchIsOff`, `TestHeldUploads_EveryRoundProbesSoNoRowGoesAfterTheSwitchGoesOff`, `TestHeldUploads_NothingPendingSendsNothing`.
- BLOCKING (data, fixed): `handleCustomerChange` said re-delivery was safe but kept no record, so a `save_customer` for a new customer whose result post failed created a second customer on re-delivery. It now stores the first result (ids and rev only) in `directive_results` before posting and re-posts it on re-delivery, like the generic path (ut-docs#4797). Test `TestHandleCustomerChange_ReDeliveryReplaysTheStoredResult`. `save_promotion` / `delete_promotion` already go through the generic deduped path.
- NIT (fixed): a promotion code is trimmed in the decoder, so a code of only spaces is refused there.

Red/green: probe tests red before the fix (`/v1/stores/sales-journal sent 2 rows while the cloud switch is off`; `want empty probe then one row, got 1 posts`), green after; re-delivery test red (`hook ran 2 times`), green after; with the feature's implementation files removed the packages do not build (21 undefined symbols).
Cloud mirror: `internal/cloudsync/cloudsync.go` (mirror id stock-receipt) changes only Tick calls and directive routing, not the stock receipt: `cloud-mirror:none`.
Gate flag: none on the till; the class is dark until the cloud's own switch for the shop is on (ut-cloud feature flag, ADR-0230), and paid-plan / main-till checks are the cloud's 402/403.
Independent review (Fable, 2026-12-21, at ecac2a579), outcome:
- BLOCKING migration gap: fixed by numbering at the last merge of origin/main (above).
- SHOULD-FIX a 4xx recorded rows as delivered: fixed. A refused row is marked refused (`refused_at` in `sales_journal_uploads` / `promotions_cloud_uploads` with `refused_hash`, `customer_cloud_refusals`, `customer_cloud_tombstones.refused_at`), never held, and offered again after 24 h or when it changes; rows the cloud lists as rejected inside a 2xx are marked refused too; when every row of a split batch is refused the class pauses and nothing is recorded. Tests `TestHeldUploads_A400ToEverythingRecordsNothing`, `TestHeldUploads_EveryRowRefusedPausesAndRecordsNothing`, and `TestPushSalesJournal_ARefusedSaleDoesNotBlockTheQueue` (refused sale not held, retried only after the back-off).
- SHOULD-FIX `SELECT *` could send a future column: fixed. Only columns listed in `customerCloudColumns` leave the till; `TestCustomerCloudColumnsAreAllClassified` fails for an unclassified column.
- SHOULD-FIX one leaked row batch after the switch went off: fixed by the per-round probe (above).
- SHOULD-FIX a crash between creating a customer and storing the result created it twice on re-delivery: fixed. `CreateCustomerForRequest` writes the request id in the create's own transaction (`customer_cloud_requests`) and returns the existing customer for a repeated request. Test `TestCloudSaveCustomer_SameRequestCreatesOnce` (red: two different customer ids).
- SHOULD-FIX rows were read before the probe: fixed, a pending check comes first, then the probe, then the read. Not fixed: the pending check is the same sales-to-ledger join with LIMIT 1, so a caught-up till still scans its sales (primary-key join) every 5 minutes; a watermark is a follow-up.
- SHOULD-FIX internal note in this record: replaced by this outcome. Cloud-mirror line: in the PR description.
- NIT a sale no longer found was recorded at rev 0: fixed (skipped). NIT promotion code trim: fixed.
- Re-review (Fable, at 42b7e8c55): nothing blocking. SHOULD-FIX stale docs-shots surface hash: refreshed. NIT sample customers were uploaded: fixed (`is_sample_data = 0`). Left and recorded: a switch-off part-way through a round still sends the rest of that round's batches (the next round probes); a re-delivered edit after a crash reports "changed on the till" (nothing written twice); `customer_cloud_requests` is not pruned (ids and times only).
- NIT left for follow-up: `marketing_consent` as optional on an edit (today a my. edit always states it), phone re-normalisation not bumping rev, unused counters kept for the Settings progress line card, no test of the shop-move ledger reset.
Red/green for the review fixes: with the previous implementation the new tests do not build (`paused` undefined, `SalesJournalPendingList` arity, `customerCloudColumns` undefined) and `TestCloudSaveCustomer_SameRequestCreatesOnce` fails with two different customer ids; all pass after.
