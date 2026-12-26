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
- The guard runs once more on every serve of the LAN copy. Changed by the
  Reviewer (finding R1 below): one warning per served page with the count
  and up to five sale ids, not one per payment.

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
independent Reviewer pass followed: see "Independent review" at the end.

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

## Independent review (Reviewer: Fable 5.2; the Dev was Opus)

Scope: `git diff origin/main...HEAD` at 8e1ebb434 (merge bc29728f8 of the
archive-slip branch, migration 175, plus the feature). Read against ut-docs
`origin/main` (fe30aded): ADR-0276 Amendment 2026-12-24, ADR-0155 Amendment
2026-12-24, `pos-lan-sales-mirror` 1.3.0, the 41 shared vectors.

Verdict: **approve, with the fixes below committed on top**. No blocker.

### Checked and found right

- Guard equals ADR item 4: ASCII digits only; chain regex and every run of
  whole neighbouring groups, 12 to 19 digits, first digit 2 to 6, Luhn; the
  masked clause with rune count 12 or more and no upper limit; separators
  one space or one dash. `testdata/slip-pan-guard-v1.json` is byte-identical
  to ut-docs `origin/main` (`cmp`).
- Slip text is never logged: both warnings carry ids and counts; no error
  string wraps a slip (SQL errors carry no parameters). Now pinned by tests
  on both paths (R3).
- Cloud row: payments map field by field; `masked_pan`, `auth_code`,
  `reference`, `terminal_id`, `trace_id`, `voucher_id`, `paid_at`,
  `tip_recipient` are never mapped and the classification test fails on a new
  or stale field. `ReceiptText` stays on the live sale detail's never-list.
- Hash: `omitempty` on a plain string keeps a payment without a slip byte
  for byte as before (the legacy-struct test encodes the old four-field
  payment; field order is the same because `Payments` is the last field).
- One LAN serve point: `LoadMirrorSales` is the only reader behind the feed
  (`sync_sales_mirror.go:371`) and the state pages (`:563`). The cloud guard
  sits in `journalSaleOf`, before the hash and the upload.
- Migration 176: one `ADD COLUMN`, applied once by the versioned runner,
  checksum pinned; 175 the same on `payments_archive`, and
  `resetArchiveTables` drives both the archive and the restore, so the slip
  survives both. `reimport_manifest.go` needs no change (no new table).
- Adopt on promote copies the column; the pages test reprints it.
- Mixed versions: an older receiver decodes with plain `json.Unmarshal` (no
  `DisallowUnknownFields` in `sync_sales_mirror_pull.go`), so it ignores the
  key; an older main sends no key, the new receiver stores NULL. There is no
  digest over a record, so the extra key cannot cause a re-sync loop.
- SQL only in `internal/data` and the migrations; mirror tables only in
  `sales_mirror_repo*.go`; no money type touched; no till screen, no i18n
  key; nothing on the sale path (offline-first unaffected).
  `internal/cloudsync/cloudsync.go`, `internal/pages/sync_sales.go` and
  `sync_api.go` are untouched (open PR #3118).
- No real shop or client name in test data; no secret literal.

### The Dev's first deviation is true; what the ADR must say

`salesJournalPendingWhere` (`internal/data/sales_journal_repo.go`) makes a
sale pending only when it has no ledger row, when the fingerprint of its
`sales` row moved (status, total, voided_at, customer, till, receipt and
display number), or when the cloud refused it and the back-off passed.
Payments are not in the fingerprint. The content hash (which does include
the slip) is computed only for a sale that is already pending. So:

- **Upgrade: no card sale the cloud already holds is sent again.** It is not
  even read. Pinned by the new
  `TestPushSalesJournal_HeldCardSaleWithSlipNotResentOnUpgrade` (zero
  requests, probe included).
- Such a sale goes again only when its `sales` row changes later (a void, a
  customer attached, a receipt number). Then its hash differs because of the
  slip and it is sent once at `rev + 1` with `receipt_text`; the cloud keeps
  the first rev's payments, so it still has no slip there.
- A sale the cloud refused before the upgrade is retried with its slip.

ADR-0276 Amendment item 3 says the opposite ("A sale already held with a
slip on the till gets a new hash and is sent once more at `rev + 1`"). The
outcome it accepts is the same; the sentence should read:

> A sale the cloud already holds is not sent again because of its slip: the
> till chooses what to re-read from a fingerprint of the sale's own row
> (status, total, void time, customer, till, receipt and display number),
> which does not cover payments, so the upgrade itself causes no upload.
> Such a sale is built again only when that fingerprint moves (for example a
> void or a customer attached later); its hash then differs because of the
> slip and it is sent once at `rev + 1` with `receipt_text`. The cloud keeps
> the lines and payments of the first `rev` (unchanged rule above), so a
> card sale first held before the upgrade stays without its slip in the
> cloud. A sale the cloud had refused is retried with its slip.

Two smaller wording points for the same amendment, item 4: the till also
withholds a slip that is not valid UTF-8 (JSON would otherwise replace the
bad bytes, so the text would no longer be "as printed"); and for the LAN
copy the warning is one line per served page with the count and up to five
sale ids.

### Findings

- **R1 (low, fixed): LAN warning once per payment per served page.** A plugin
  whose slips all trip the guard (for example a merchant id that passes the
  Luhn check) wrote one line per card payment for every additional till, and
  hundreds at once on a re-sync page. `LoadMirrorSales` now logs one line per
  call: the count and up to five sale ids (`mirrorWithheldLogIDs`). Red
  first: `TestMirrorServeWithheldSlipsLogOneLineNeverTheText` ("logged 8
  lines, want 1"). The cloud path already logs once per sale built, and a
  held sale is not rebuilt, so it needed no change.
- **R2 (low, fixed here; follow-up in ut-docs): the shared vectors do not
  reach three edges of clause (a).** Changing the lowest first digit 2 to 3,
  the highest 6 to 9, or the length limit 19 to 20 left all 41 vectors
  green, so the till and the cloud could differ there unseen. Added
  `TestWithheldBrandRangeAndLengthEdges` (Luhn-valid numbers starting 2, 6,
  7 and 1, and one unbroken 20-digit group); each of the three mutations now
  fails it. The same five cases belong in the ut-docs vectors file, with the
  PR that adds the copies to `check-vendored-copies.sh` (the vendored file
  here stays byte-identical until then).
- **R3 (low, fixed): nothing pinned "the slip text is never logged" or the
  upgrade behaviour.** Added `TestPushSalesJournal_SlipTextNeverLogged`
  (sent and withheld slips; fails when the warning is made to carry the
  text) and the held-card-sale test named above.
- **R4 (low, fixed): help text.** `web/help/en/printing.md` "Card slip text
  on the receipt" now says the slip goes with the copy of every sale and
  that a slip that seems to hold a full card number is left out of the copy.
- **R5 (info, accepted): `Shareable` refuses invalid UTF-8.** Correct and
  safer than the ADR's wording; ADR text above.
- **R6 (info, accepted): the receiving till stores the slip the main till
  sent without running the guard again.** The contract puts the guard on
  the serving side; after a promote the new main till guards again before it
  serves or uploads.

### TDD claims re-verified (code under test changed back, test run, restored)

| Change put back | Test | Result |
|---|---|---|
| LAN guard bypassed in `LoadMirrorSales` | `TestMirrorServeCarriesSlipText` | FAIL "s2: a slip with a card number is served" |
| adopt SQL without `receipt_text` | `TestMirrorAdoptCopiesSlipText` | FAIL "adopted slip = {Valid:false}" |
| `resetArchiveTables` without `receipt_text` (#8721) | `TestResetThenRestoreRoundTrip_ReceiptText` | FAIL "archived receipt_text = \"\"" |
| `omitempty` dropped | `TestPushSalesJournal_SaleWithoutSlipHashUnchanged` | FAIL "posts = 1, want 0" |
| cloud guard bypassed | `TestPushSalesJournal_WithholdsSlipWithCardNumber` | FAIL "a slip with a card number was sent" |
| slip not mapped onto the row | `TestPushSalesJournal_CarriesSlipText`, `..._SlipChangeResendsOnce` | FAIL "receipt_text = <nil>" (both) |
| clause (b) floor 12 to 13; (a) floor 12 to 13; limit 19 to 18; highest digit 6 to 5 | `TestWithheldMatchesSharedVectors` | FAIL (each) |

All green again after restore; `git status` showed only the Reviewer's own
changes.

Pre-flight: till user-visible behaviour: `web/help/en/printing.md` updated
(no screen changed, so no screenshots); `en.json` key: n/a (none added);
ADR: amended in ut-docs already, item 3 correction deferred to a ut-docs
change (text above); reference page: `pos-lan-sales-mirror` 1.3.0 in
ut-docs, updated; README: n/a (no claim changed); review record: this file.

### Gate after the fixes (local, macOS, 2026-12-24)

- `gofmt -l .` empty; `go build ./...`, `go vet ./...` OK; `golangci-lint
  run ./...` 0 issues; `shellcheck scripts/ci/*.sh` 0 issues.
- `go test -count=1 -timeout 45m`, one package at a time, with
  `CHANNEL_ORDER_SCHEMA` and `DOCS_DIR` pointing at a `git archive` of
  ut-docs `origin/main` in a fresh temp dir: `internal/cardslip` ok,
  `internal/cloudsync` ok, `internal/data` ok, `internal/db` ok.
  `internal/pages`: only the tests this change touches
  (`-run 'SalesMirror|Help|CloudLinkSaleDetail|ReceiptText'`): ok. The full
  `internal/pages` run was not repeated by the Reviewer.
- Guards: data-access, sales-mirror-isolation, fixed-dates,
  deadcode-baseline-growth, migration-version-collision, card-data-schema,
  private-repo-links, mail-addresses, help-topics, help-drift,
  compliance-claims: all pass.

### Deferred

- ut-docs: correct ADR-0276 Amendment item 3 (text above) and the two item 4
  wording points; add the five edge cases of R2 to the shared vectors
  (then re-copy here and in ut-cloud).
- Merge `main` after universal-till#3120 (migrations 173, 174) lands and
  re-run the gate; that branch was not merged in here.


## Shared vectors: 46 cases (2026-12-24)

The shared guard vectors grew from 41 to 46 (five full-number edge cases from the till review: first digit 2, 6, 7 and 1; one unbroken group of 20 digits; the first 41 unchanged). The copy here is byte-identical to ut-docs `reference/contracts/fixtures/slip-pan-guard-v1/vectors.json` and all 46 pass with no code change.

## Merge of main before the PR (2026-12-25)

`origin/main` (4af7dec7e, 49 commits, among them #3118 which changed
`internal/cloudsync/cloudsync.go`, `internal/pages/sync_sales.go` and
`sync_api.go`) merged in at 026f926d4. No conflict; `CHANGELOG.md` merged by
itself and the entry is still under Unreleased. Main still ends at migration
172, so the numbers stay 175 and 176 and the pins in
`shipped_migrations_test.go` are unchanged; this branch defines no 173 or 174
(#3120 holds them and merges first).

Gate on the merge result (local, macOS): `gofmt -l` empty, `go build ./...`
OK; `go vet` and `golangci-lint run` on `internal/cardslip`, `cloudsync`,
`data`, `db` and `pages`: OK, 0 issues. `go test -count=1`:
`internal/cardslip`, `internal/data`, `internal/db/...` and the full
`internal/pages` ok. `internal/cloudsync` ok with `CHANNEL_ORDER_SCHEMA`
pointing at ut-docs `origin/main` (ffde8cf7); without it only
`TestChannelOrderVendoredSchemaIsCurrent` fails, because the shared ut-docs
checkout on this machine is on an old branch. Guards
migration-version-collision, data-access, sales-mirror-isolation,
card-data-schema and fixed-dates pass. The shared vectors are byte-identical
to ut-docs `origin/main`.

Independent review state: the Reviewer read the diff at 8e1ebb434 and
committed the fixes at 660d58ea3. Not read by an independent reviewer:
3588bc238 (vectors file 41 to 46 cases, test data only) and how the merged
code of #3118 meets this change.

## Merged with main after v0.46.0 (2026-12-26)

Main has other migrations 175 to 177, so the two here are now `178_payments_archive_receipt_text.sql` and
`179_mirror_payments_receipt_text.sql` (175 and 176 above). The statements and their checksums are unchanged. No released till ran them under the
old numbers. Independent review of this step: pending.
