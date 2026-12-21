# Review: test_mode stamp on sales, refunds and Z reports (ut-docs#8080 slice 2)

Date: 2026-12-21. Branch `feat/8080-test-mode-stamp`, PR #2983. Diff reviewed: `git diff origin/main` of the staged merge of `origin/main` (migration renumbered 148 → 165, then → 168 after main took 165–167), 20 files.

Reviewer: Claude Opus 5.5, an independent reviewer. A different model wrote the code.

## What changed
- Migration `168_test_mode_stamp.sql` adds a nullable `test_mode` column to `sales` and `report_archive`, both with `CHECK (test_mode IN (0, 1))`, and to `sales_archive` with no CHECK. This is the same shape as migration 137 (`tax_inclusive`). There is no backfill. The checksum is pinned in `shipped_migrations_test.go`.
- `InsertSale` and both `ArchiveReport` statements write the stamp inside the INSERT with `COALESCE((SELECT 1 FROM settings WHERE key = ? AND value = 'true'), 0)`, bound to `entitlement.test_shop`. Checkout, refunds and LAN journal replay (`applyJournal` → `pos.CompleteSale` → `InsertSale`) all go through this path.
- Readers:
  - `SaleDetail.TestMode` is tagged `json:"-"`, so the LAN journal wire and the cloud payload stay unchanged (ADR-0155 §3 allow-list test updated).
  - `ArchivedReportRow.TestMode` is read by all three SELECTs.
  - The reset archive cols string now includes `test_mode`.
- `testLineFor` (`internal/pages/test_shop_print.go`): a stored stamp wins over the shop's current flag. It falls back to the current flag only when the stamp is NULL. It is used by `buildReceiptDocIn` (reprint and refund slip) and by the archived Z reprint (`eod_api.go:1332`).
- Merge fallout:
  - `reimport_manifest_test.go`: overrides added for `sales.test_mode` and `report_archive.test_mode`. The generic seeder writes a string, which the CHECK rejects.
  - `sales_test.go`: removed a duplicate `CREATE TABLE settings`, because the shared schema now carries the table.

## Findings

### High
None.

### Medium
**M1: LAN journal replay stamps the receiving till's flag at replay time, not the flag of the till that rang the sale.**
- Where: `internal/data/pos_repo.go:6240` (stamp), `pos_repo.go:8181` (`TestMode json:"-"`), `internal/pages/sync_sales.go:479` (replay through `CompleteSale`).
- Rule it conflicts with: ADR-0204 says "Stamped at creation, not joined at report time".
- Failure scenario:
  1. An additional till rings real sales while it is off the LAN, and its journal queues.
  2. Staff mark the organisation as a test shop (A5 allows marking; only unmarking is blocked). The main till caches `entitlement.test_shop = "true"`.
  3. The journal reaches the main till, and those real sales are stamped `1` there.
  4. From then on, a reprint, refund slip or Z report on the main till says "TEST - not a real sale" for a real sale, while the additional till's own copy says real.
- The reverse case (test sales replayed after an unmark) is mostly closed by A5's one-way rule.
- The window is narrow, and the PR already lists "a `test_mode` field on the journal wire" as out of scope.
- Fix (follow-up slice, not a blocker for this PR): add `test_mode` to the journal wire as `*bool` with `omitempty`. Have `CompleteSale` pass it through to `InsertSale`. Fall back to the local flag only when the peer did not send it, which is the `tax_inclusive` #7593 pattern.
- Status: accepted for this slice. It must be tracked as a follow-up on #8080 (checklist line or Backlog card), never silent.

### Low
**L1: Adopting the previous main till's sales copies them without the stamp.**
- Where: `mirrorAdoptSQL` in `internal/data/sales_mirror_repo_copy.go:746`.
- The adopted sales get `test_mode = NULL`, so reprints fall back to the current flag.
- This is correct for now. `mirror_sales` has no `test_mode` column (it has no `tax_inclusive` either), so there is no stamp to copy. NULL ("unknown, use the current flag") is the honest value, and writing 0 or 1 from the adopting till's flag would invent a stamp.
- Under A5's one-way rule, the fallback almost always gives the right answer.
- Fix (follow-up, with the 094 mirror item the PR already defers): add `mirror_sales.test_mode` and the mirror wire field, then copy it in `mirrorAdoptSQL`.
- Status: accepted.

**L2: A missing settings row stamps 0 permanently.**
- Where: `internal/data/test_mode_stamp.go:13`.
- Scenario: a till linked to a test shop rings sales before its first successful entitlement pull. Those sales are stamped 0 for good, whereas slice 1 would have shown TEST on a later reprint.
- This matches ADR-0204 A6 ("a till that never checked in is live") and slice 1's `entitlement.TestShop`.
- No change needed. It is recorded so that nobody "fixes" it to NULL without an ADR note.
- Status: accepted, matches the ADR.

**L3: The retention export JSON gains a field.**
- Where: `ArchivedReportRow.TestMode` with `json:"test_mode"` (`pos_repo.go:3882`).
- The retention export JSON now carries `test_mode`, which is `null` for older closes. This is additive and has no other marshalling consumer (the export builds `EODCloseExport`, and the Reports page reads fields).
- Status: accepted.

**L4: `sales_archive.test_mode` has no CHECK.**
- This is the same as the precedent in 137 (`sales_archive.tax_inclusive`). The archive is written only by copying from `sales`, which is CHECKed.
- Status: accepted.

## Checked, no finding
- **Migration:**
  - The change is append-only (`ALTER ... ADD COLUMN`) with no backfill and no UPDATE of `sales`, so the 094 update trigger never fires.
  - `CHECK (x IN (0,1))` with NULL evaluates to NULL, so the row passes and old rows stay valid.
  - The pin matches (`TestShippedMigrationsUnchanged` passes).
  - The migration test asserts NULL on rows written before it, and asserts that the CHECK rejects 2.
- **Atomicity:** the stamp is a scalar subquery inside the same INSERT statement and transaction, with no separate read and no network call.
- **Hot-path cost:** one `settings` primary-key lookup per sale, the same cost as each existing 094 trigger gate.
- **Bind order:** checked by hand in both `ArchiveReport` variants (`testShopKey` sits before the `FROM ... WHERE kind = ?` bind). `floorArg = 5` is unchanged.
- **Additional till:** each till stamps from its own cached flag at write time. That is the right behaviour for its own sales.
- **Voids:** a void is an UPDATE, so the original stamp is kept, which is correct. Refunds are new INSERTs and get stamped.
- **`testLineFor`:**
  - nil falls back to `testShopLine`.
  - `false` gives `""`.
  - `true` gives the line.
  - Both callers pass the stored row's stamp.
- **Repository pattern:** SQL stays in `internal/data`. `data` does not import `entitlement`; the key is duplicated as a constant, with a comment saying why.
- **Other rules:** no money arithmetic is involved, there are no new i18n keys (`test_mode.receipt_line` already exists), and the change is offline-first (no network on the sale path).
- **Help:** `web/help/en/test-shop.md` is updated and the docs-shots surface hash is refreshed.
- **Merge test fixes:** both are correct. The overrides give the value the CHECK needs. The removed `CREATE TABLE settings` would otherwise collide with the shared schema; the test only inserts `key, value`.

## Verification (reviewer, run myself)
I ran these in an isolated copy (`mktemp -d` rsync of the staged tree) because the Tester was mutating the shared worktree at the same time.
- `go build ./...` passes. `go vet` on data, pages, db and pos passes. `gofmt -l internal` gives no output.
- **TDD re-check on the stamp:**
  - I replaced `testModeStampSQL` with an expression that always writes NULL. `TestInsertSale_StampsTestMode` and `TestArchiveReport_StampsTestMode` failed with "test_mode must be written non-NULL".
  - I replaced it with one that always writes 0. Both tests failed again.
  - I restored the real expression and both passed.
- **TDD re-check on `testLineFor`:** I saw the Tester's mutation of `testLineFor` (stamp 0 returns the TEST line) turn `TestTestLineFor_StampWinsNullFallsBack`, `TestReceiptReprint_UsesSaleStamp`, `TestArchivedZReprint_UsesStamp` and `TestEODCloseAndArchivedReprint_TestShopLine` red. In the clean copy they are green.
- **Green on the clean copy:**
  - `go test ./internal/data -run 'TestInsertSale_StampsTestMode|TestArchiveReport_StampsTestMode|TestGetSaleDetail_TestModeTriState|TestArchivedReportRow_TestModeTriState|TestResetThenRestoreRoundTrip_TestMode'`
  - `go test ./internal/db -run 'TestMigration168|TestShippedMigrations|TestReimport'`
  - `TZ=UTC go test ./internal/pages -run 'TestTestLineFor|TestReceiptReprint_UsesSaleStamp|TestArchivedZReprint_UsesStamp|TestEODCloseAndArchivedReprint|TestPrintReceiptReprint|TestRefundReceiptAutoPrint|SaleDetail|TestTestShop'`
  - `go test ./internal/pos -run TestCompleteSale_StoresRemoteOrderNoOutcome`
- **Not run:** the full `internal/pages` and `internal/pos` suites. CI runs them. The Dev notes record 4 failures that depend on the time zone and come from main, unrelated to this change.

Pre-flight:
- Till user-visible behaviour: `web/help/en/test-shop.md` updated. docs-shots surface hash refreshed; no screenshot changes, because this is print-only text. `reference/` page n/a (ADR-0204 already describes the stamp). `README.md` n/a.
- New `en.json` key: n/a (none added).
- Plan/price, platform claim, my./partner./admin UI, ADR, plugin type: n/a.
- Any change: this record. The follow-ups for M1 and L1 (journal wire field, mirror column) must sit on #8080 as tracked items. They are listed in the PR's out-of-scope note, but I could not confirm a card or checklist line exists. Not checked here; the orchestrator must confirm it.

## Verdict
**Approve.** The fixes are follow-ups only (M1 and L1 tracked on #8080). Nothing blocks merging this slice once CI is green.

## Deferred
- Journal wire `test_mode` so a replayed sale keeps the stamp of the till that rang it (M1).
- `mirror_sales.test_mode` plus copying it in `mirrorAdoptSQL` (L1).
- Already listed on the card: sending the stamp to ut-cloud, and report exclusion of test sales.
