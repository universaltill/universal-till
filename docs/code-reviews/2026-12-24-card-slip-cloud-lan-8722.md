# 2026-12-24 card slip text in the cloud sales journal and the LAN sales copy (ut-docs#8722)

Branch `feat/8722-slip-text-cloud-lan`, from `origin/main` plus a merge of
`fix/8596-archive-slip` (40d470aa4, migration 175, card #8721, shipped in the
same PR). Decision: owner, 2026-12-24; ADR-0276 Amendment 2026-12-24 and
ADR-0155 Amendment 2026-12-24 (ut-docs branch `docs/8722-slip-text-cloud-lan`);
contract `pos-lan-sales-mirror` 1.3.0; shared vectors
`reference/contracts/fixtures/slip-pan-guard-v1/vectors.json` (41 cases).

## What shipped

- `internal/cardslip` (new, stdlib only): `Withheld(s)` is the card-number
  guard of ADR-0276 Amendment item 4: (a) a full card number, meaning a run
  of whole digit groups joined by one space or one dash with 12 to 19 digits,
  first digit 2 to 6, Luhn valid, tried from every group start (one unbroken
  group over 19 digits is never a candidate); or (b) a masked number that
  shows a digit before its mask, 12 or more runes without separators, no
  upper limit. ASCII digits only. `Shareable(s)` adds the wire bounds: not
  empty, valid UTF-8, at most 4,096 runes, no control character except line
  feed. `testdata/slip-pan-guard-v1.json` is a byte-for-byte copy of the
  ut-docs vectors; ut-cloud runs the same file.
- `internal/cloudsync/sales_journal.go`: `JournalSalePayment.ReceiptText`
  (`receipt_text,omitempty`), filled only through `cardslip.Shareable`.
  `journalSaleOf` stays pure and returns the withheld count; `buildJournalRow`
  logs the sale id and the count, never the text. `omitempty` keeps a sale
  without a slip byte-identical to before, so held sales are not re-sent.
- `internal/data/sales_mirror_repo.go`: `MirrorPayment.ReceiptText`
  (`*string`, `receipt_text`, null when none, like `masked_pan`). Read in
  `mirrorLoadPaymentsSQL` and guarded right after the scan in
  `LoadMirrorSales`, the one serve point of the feed and the state pages. A
  refused slip is served as null with a warning naming the sale and payment
  ids.
- `internal/data/sales_mirror_repo_copy.go`: the copy stores it in
  `mirror_payments.receipt_text`; `AdoptCopy` copies it into
  `payments.receipt_text`, so a promoted till reprints the slip through the
  normal receipt path.
- Migration `176_mirror_payments_receipt_text.sql` (`ALTER TABLE
  mirror_payments ADD COLUMN receipt_text TEXT`, NULL = no slip), pinned in
  `shipped_migrations_test.go`.
- `internal/pages/cloud_link_sale_detail_test.go`: `ReceiptText` stays on the
  live sale detail's never-list (ADR-0155 Amendment 2026-12-24); only the
  comment changed.
- `CHANGELOG.md`: one Unreleased entry. No version bump, no release.
- No till screen changes, so no help topic or i18n key.

Structured card fields (`masked_pan`, `auth_code`, `terminal_id`, `trace_id`,
`reference`, `voucher_id`, `paid_at`, `tip_recipient`) still never go to the
cloud row. `TestJournalSaleClassifiesEverySaleDetailField` now classifies
`SaleDetailPayment` and `SaleDetailLine` too, and fails on a stale name.

## Tests (red first)

- `internal/cardslip`: `TestWithheldMatchesSharedVectors`,
  `TestShareableBoundsAndControls`. RED: build failure (undefined), then with
  a stub, 12 vector failures and 3 bound failures. After the reviewer's
  vector update (22 to 41 cases), RED again on "leading digits after another
  number" and "leading digits before another number" until clause (b) lost
  its upper limit. A differential run against the reviewer's Python
  reference over 200,000 random strings gave 0 mismatches (not committed).
- `internal/cloudsync`: `TestPushSalesJournal_CarriesSlipText` (RED:
  `receipt_text = <nil>`), `TestPushSalesJournal_SlipChangeResendsOnce` (RED:
  `rev 2 receipt_text = <nil>`). Two could not fail before the change, so
  they were proved by mutation after it:
  `TestPushSalesJournal_SaleWithoutSlipHashUnchanged` fails with
  `posts = 1, want 0` when `omitempty` is dropped;
  `TestPushSalesJournal_WithholdsSlipWithCardNumber` fails with "a slip with
  a card number was sent" when the guard is bypassed. The extended
  classification test passes before and after (the field already existed).
- `internal/data`: `TestMirrorServeCarriesSlipText`,
  `TestMirrorApplyStoresSlipText`, `TestMirrorAdoptCopiesSlipText`. RED:
  build failure (no field). Mutations after the change: guard bypassed, then
  `s2: a slip with a card number is served`; apply without the column, then
  `s1 mirror slip = {Valid:false}`; adopt without the column, then
  `adopted slip = {Valid:false}`.
- `internal/db`: `TestMigration176_MirrorPaymentsReceiptTextNullable`. RED:
  "mirror_payments lacks receipt_text after 176".
- `internal/pages`: `TestSalesMirrorPromotedReprintShowsSlip` (main till
  card sale with a slip and one with a card number, pull, promote, reprint).
  Written after the data change; RED proved by putting the two data files
  back to `HEAD`: "copy slip = {Valid:false}".
  `TestSalesMirrorFeedOldReceiverIgnoresSlip` documents that a receiver
  older than 1.3.0 ignores the key.
- `TestPushSalesJournal_PostsWholeSaleWithAllowListOnly` unchanged and green.

## Differences from the design (code and ADR followed)

- `TestPushSalesJournal_SlipChangeResendsOnce`: the ledger's fingerprint
  (`salesJournalFPExpr`) covers the sales row, not its payments, so a slip
  that appears later does not on its own make the sale pending. The test
  pins the real behaviour: the slip goes at `rev + 1` with the next change
  to the sale (here a void), once. This also means a card sale held before
  the upgrade is not re-sent just because it has a slip (ADR-0276 Amendment
  item 3 says it is sent once more); the outcome the ADR accepts is the same
  (the cloud has no slip for it), only without the extra upload.
- `Shareable` also refuses invalid UTF-8. The till's capture
  (`pluginReportedReceiptText`) already drops invalid bytes, so a stored slip
  never has any; this only makes the rune bound unambiguous.
- The guard runs once more on every serve of the LAN copy, so a slip with a
  card number logs a warning each time a page with that sale is served.
  Sale and payment ids only.

## Depends on

- universal-till#3120 (migrations 173, 174): main has no 173 or 174 until it
  lands. The migration runner and the tests accept the gap (the 176 test
  migrates to 175 and then 176). Merge after #3120 and re-run the gate.
- Release order (ADR-0276 Amendment item 9): ut-docs, then ut-cloud deployed
  (accepting `receipt_text`), then this till release. An old cloud refuses
  rows carrying the field (retried later, nothing lost).
- Follow-up ut-docs PR: add both `slip-pan-guard-v1` copies to
  `scripts/check-vendored-copies.sh`.

## Review

Dev self-review of the full diff: SQL only in `internal/data` and the
migration; mirror tables named only in `sales_mirror_repo*.go`; no amount
types touched; the slip text never reaches a log line (both warnings carry
ids and counts only); no structured card field added to any wire. An
independent Reviewer pass is still owed by the pipeline before merge.

## Gate

Local, macOS, 2026-12-24, machine shared with other lanes (load average up
to 190). Vectors re-copied from ut-docs `docs/8722-slip-text-cloud-lan`
HEAD 495fff54 (41 cases, byte-identical) before the final run.

- `gofmt -l .`: empty. `go build ./...`, `go vet ./...`: OK.
  `golangci-lint run ./...`: 0 issues. `shellcheck scripts/ci/*.sh`: 0 issues.
- `go test -count=1 ./...`: every package ok, except packages that hit the
  default 10-minute timeout under that load (`catalogpull`, `db`,
  `offsitebackup`, `pages`, `plugins`); each re-run alone with
  `-timeout 45m` (CI runs these with 20m or 30m): all ok. `channelactions`
  and `cloudsync` vendored-schema tests compare against the shared ut-docs
  checkout, which sits on an old branch; both vendored files equal ut-docs
  `origin/main` (cloudsync re-run with `CHANNEL_ORDER_SCHEMA` pointing at
  that copy: ok).
- `go vet -tags 'tsecryptovision tsesim'` (tse packages), `go build -tags
  release ./...`, `go build -tags devplugins ./...` and the devplugins test
  step: OK.
- Every `run:` step of the `ci.yml` `build` job run locally: pass, including
  guard-data-access, guard-sales-mirror-isolation,
  guard-migration-version-collision, guard-migration-tag-compare,
  guard-card-data-schema, guard-core-neutral, guard-deadcode-baseline-growth,
  guard-fixed-dates, guard-mail-addresses, guard-private-repo-links,
  guard-i18n, docs-shots and help guards, gen-licenses check, Windows vet and
  icon check. guard-sdk-hostfns passes with `DOCS_DIR` set to a current
  ut-docs. Not passing locally, and failing the same way on a clean
  `origin/main` worktree (macOS BSD `sed`/`date`, no PyYAML, CI-only
  runner setup), none of them touched here: release-orphan-tag-sweep,
  ios-screenshot-bridge, guard-pipefail-grep-q, guard-competitor-naming,
  guard-help-breadcrumbs, guard-help-terms, guard-android-i18n and
  guard-android-backup-rules regression tests, prune-stale-worktrees test;
  the `RUNNER_TEMP` cache-prep and sudo apt steps were not run.
- `guard-fixed-dates` first flagged the changed never-list line in
  `cloud_link_sale_detail_test.go` (a date in its trailing comment); the
  comment now cites ut-docs#8722 instead.
