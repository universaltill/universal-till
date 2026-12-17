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
