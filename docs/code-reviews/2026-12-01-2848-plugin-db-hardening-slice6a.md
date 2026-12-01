# Review: plugin database hardening + ADR-0129 slice 6a (epic ut-docs#2848)

- **Branch**: `feat/2848-plugin-db-hardening-slice6a` (universal-till) +
  `docs/2848-plugin-db-rules` (ut-docs). One batch, one combined review.
- **Cards**: #7273 (refuse `pragma_` table functions), #7241 a-d (import
  pragmas, typed `ErrModuleNotLoaded`, blob-dir symlink refusal, handover
  cap 240 + migration 138), #7236 (retained plugin data in backups),
  #7238 (migrate plugin databases after a restore, hold as broken), #7271
  (`newest_first` on `sales.receipts.v1`), #3180 part 6a (`provides`
  resolution with the legacy shim, fiscal exclusivity, plugin-id literals
  out of core pages).
- **Authors**: Sonnet Dev agents (packages A, B, C, D). **Reviewer**: Opus
  5.5 (a different model; Fable unavailable until 2 Dec). Tester: Opus,
  PASS on every card (`tester.md`, mutation-verified).
- **Pre-flight**: help topic → **finding R2** (`web/help/en/backups.md`
  stale); `make docs-shots` → needed with R2 (topic hash), otherwise only
  surface-hash entries (commit needs `Docs-Shots-Unchanged: true`);
  en.json → no key; `reference/` → updated (ut-docs PR: plugin-views 1.9.0,
  plugin-host-functions, plugin-data-handover); amended ADRs → ADR-0121
  amendment + ADR-0129 note, `guard-adr-index` ok, nothing superseded;
  README → n/a (no plan/capability claim); host function / manifest field →
  none (ABI stays 2); RTL / UI tokens → n/a (no template change).

## What was checked

- Full diff of every production file (`git diff origin/main` + the 17
  untracked files) and the 5 docs files.
- SQL guard: substring check on lower-cased whole text, case/quoting/
  bracket forms all contain `pragma_`; only pending migrations are split
  and checked (`migrate.go:136-142`), so the ADR claim "applied migrations
  are not checked again" holds. Grep of all 22 local `ut-plugin-*`
  checkouts for `pragma_`: no hit (closes the Tester's gap).
- Restore path traversal: entry paths are whitelisted shapes split on `/`;
  ids/dir names start with `[a-z0-9]`, `..`, `\`, `:`, control chars and a
  leading `/` refused; every parent created one level at a time with an
  Lstat check; a retained tree needs an archived `removed.json` (one chunk,
  ≤4 KiB, `plugin_id` equal to the dir's id). No bypass found.
- Blob dir: Lstat of `plugin-data/<id>` and `/blobs` on every host call,
  `Mkdir` per level instead of `MkdirAll` through a link. A TOCTOU window
  remains between check and open, but only a local OS user can plant a
  link there (the guest has no filesystem); accepted.
- #7238: marker written by both `ApplyPendingRestore` and
  `RecoverInterruptedRestore` before `RestoreBackupPluginData`; pass runs
  before `plugins.Init`; recover() on the whole pass and per plugin; hold
  is read in `WasmRuntime.Sync` (the only installed-module load path;
  `DryAskWasm` is the pre-install check); hold is released by a successful
  `migrateDataWith` and re-set if that install is undone.
- 6a fiscal: see "Fiscal behaviour" below.
- Migration 138: new file, additive `ADD COLUMN ... NOT NULL DEFAULT 0`,
  checksum pinned; no frozen migration edited.
- TDD re-verified personally (scratch copy, not the shared tree): guard.go
  `"pragma_"` -> `"pragma_database_list"` made
  `TestImportQueryRefusesPragmaFunctions_7273` (and the other `_7273`
  tests) fail with `err = <nil>, want ErrStatementRefused`; restored ->
  `go test ./internal/db/plugindb/ -run '_7273|_7241'` ok. The other
  mutations are the Tester's (12 rows in `tester.md` §1).

## Fiscal behaviour (6a treated as a fiscal change)

- Exclusivity: `FiscalProvidesConflict` now runs on
  `data.EffectiveProvides` (declared, else the shim), and
  `CapabilityProviderOwner` also finds a shimmed installed plugin with no
  `plugin_provides` row. Effect: a plugin declaring `fiscal.register` is
  refused (install, rollback, `/enable` 409) on a till where pre-field
  tax-de is installed, and tax-de is refused where a declared provider is
  installed. tax-de (`fiscal.register`) and tax-tr (`fiscal.device`) never
  conflict with each other. No published manifest declares `provides`
  (checked: 22 local plugin checkouts), so no live shop changes. Fails
  closed on DB error as before.
- DE register tile: same result as before for every live case (DE + active
  tax-de → shown; no plugin, other country, disabled → hidden); two
  providers now resolve none. Route stays ungated (unchanged).
- Register-row storage (`data.FiscalRegisterDEPluginID`) and the TSE guard
  are untouched; no signing, receipt or Z path changed.
- Stated delta (accepted in design, TR paused): an active pre-field tax-tr
  now reports one `fiscal_device` peripheral in the cloud check-in.
- Not new but worth knowing: a fiscal plugin held after a restore is
  "broken", exactly like any other load failure today; the till keeps
  selling. Same as the existing behaviour for a broken tax plugin.

## Findings

| # | Sev | Finding | Status |
|---|---|---|---|
| R1 | Low | Docs (ADR-0121 amendment item 4, `plugin-host-functions.md`) and the code comment in `plugin_db_after_restore.go` said a held database is left "exactly as restored" / "byte-for-byte". A failed migration attempt opens the file and can switch a DELETE-journal snapshot to WAL (Tester §4): rows and ledger are unchanged, the bytes are not. | **Fixed**: docs now say "its data (rows and migration ledger) is left as restored"; comment corrected (comment-only, gofmt clean). |
| R2 | Medium | Manual (#324): `web/help/en/backups.md` line 53 lists what a restore brings back but says nothing about plugin data, nor that after a restore a plugin can show as **Broken** until a newer version is installed or the next start (new shop-visible outcome of #7238). | **Fixed** (Dev, 1 Dec): three sentences in `backups.md` (plugin data incl. retained data comes back; a held plugin shows **Broken**, data kept as restored, till still sells; update/reinstall clears it). `make docs-shots` ran in the `ut-docs-shots:amd64` image (228 passed); only `manifest.json` taken, no PNG changed; `guard-docs-shots.sh` and `run-docs-shots-guard.sh` pass. |
| R3 | Low | `plugin-views.md` "Versioning" first bullet said a view's arguments are frozen, the new bullet allows adding an optional one. | **Fixed**: "Its existing arguments, their bounds and its result shape are frozen". |
| R4 | Nit | `settingNoticeKey` now does a DB query (`isAIProvider`) for every settings row of every plugin before switching on the key; only 3 keys can ever return a notice. Checking the key first would cut it to ≤3 queries per render. | Not fixed (gate run in progress on this tree; cheap indexed query). Dev may reorder in the same branch. |
| R5 | Nit | `TestOpenImportCorruptCellIsACleanError_7241` passes without the pragmas (Tester §1); the pragma read-back test carries the AC. | Accepted. |
| R6 | Nit | New handover tests use `time.Date(2026, 11, 28, …)` (within 60 days); the runner takes `now` as an argument, no real-clock compare, and `guard-fixed-dates` passes. Mirrors the existing test. | Accepted; a `fixed-date:ok` marker would be tidier. |
| R7 | Info | Held `newer` plugin on a replica is re-fetched by `convergePluginSet` every sync tick for the first 5 tries (30 s apart), then every 10 ticks (Tester §3). Bounded. | Follow-up card (Tester's wording): skip the marketplace re-fetch while the hold reason is `newer`. |
| R8 | Info | `.pre-upgrade/restored.db` is rewritten at each boot while a `failed` hold lasts. | Accepted in design risks. |
| R9 | Info | A third-party plugin declaring `ai` whose id sorts before `com.universaltill.integration-ai` becomes the background-removal settings source (warning logged). No manifest declares `provides` today. | Accepted (design delta 2, ADR-0129 §2). |

No correctness, data-loss or security defect found in the code.

## Rulings on dev-D.md points

1. `plugin-views.md` versioning bullet (optional argument = additive,
   minor): **accepted**. It matches ADR-0039 ("minor for
   backward-compatible additions") and the -4 refusal of an unknown
   argument on older tills is real (`wasm_views.go` ParseArgs). Paired with
   fix R3 so the section does not contradict itself.
2. Migration 138 named in the docs: **correct** (file exists, 137 was the
   last). Keep the docs and code PRs in lockstep if B is renumbered.
3. "A LAN join counts": **correct**, the join goes through
   `ApplyPendingRestore`, which writes the marker.
4. Stale heading "The views (1.6.0)": out of scope; leave or fix in a
   later docs tidy.
5. PR body note (argument table lives in the contract file): for the PR
   writer.
6. Off-site exposure sentence: **keep it**. Live plugin data already goes
   to the encrypted off-site backup since #3157; retained data is the same
   class, encrypted the same way, and a restore keeps the retention clock
   so purge still runs. Owner awareness item, not a blocker.

## Verdict

**APPROVE after fixes**: R1 and R3 fixed in this review; R2 (help topic +
docs-shots) must land in this branch before merge, or be explicitly
deferred to a card by the orchestrator. Merge also waits for the
re-run `go test ./...` + race targets (gate2) to be green.

## Deferred

- R7 card: ut-docs#7612 (held `newer` plugin re-fetch on replicas).
- R4 optional tidy.

## Orchestrator follow-up (1 Dec)

- R2 fixed as above. Gate on the merged tree (load avg 150-200 from other runs):
  gofmt, build, vet, golangci-lint (0), 10 guards green; `go test ./...` green except
  load-timing tests that fail identically on a clean `origin/main` worktree
  (pages tax first-load deadline x3) or sit in untouched code (data stock-upload
  speed asserts under `-race`), and the cloudsync vendored-schema check, which is a
  main-vs-main drift; `internal/plugins` full run green with a 4h timeout; race:
  no DATA RACE reported.

## Merge with main + renumber (1 Dec)

Uncommitted merge of `origin/main` (5e6e2be4a) into 2fb2d3052. Main shipped
`136_sales_pushed.sql`, so this batch's unshipped migration became
`137_plugin_handover_progress.sql`. Reviewer (Opus 5.5) checked:

- Merge damage: none. Every file main changed since the merge-base equals
  main's copy, and every file the batch changed equals the batch copy, except
  for the expected overlaps: `shipped_migrations_test.go` (main's 136 pin plus
  ours as 137), `pages/init.go` (main's `registerPairingJoinAPI(mux, dp, bgCtx, wg)`
  plus our `setAIProviderDB`, no conflict between them), `manifest.json`, this
  record, and the renamed migration and its test.
- `136_sales_pushed.sql` and its pin `e1570835…` are byte-identical to main.
  The 137 SQL is byte-identical to the old 136 file and the pin (`e2c5f81e…`)
  is unchanged. The runner applies migrations by version above the ledger
  watermark, so 137 runs after 136. `TestMigration137AddsProgressCount`
  starts from 136 and migrates to 137. `TestShippedMigrations*` and
  `TestMigration13*` pass. No hard-coded 136/137 in non-test Go.
- `manifest.json`: the surface hashes were regenerated. The `en/backups`
  topic hash is the sha256 of `web/help/en/backups.md` (3726d663…).
  That file is byte-identical to 2fb2d3052's and main never touched it, so
  reusing the batch's value is correct and not a stale hand-edit. The
  `multitill` hash comes from main. `run-docs-shots-guard.sh` passes.
- `go build ./...` and `guard-migration-version-collision.sh` pass.
- ut-docs `docs/2848-plugin-db-rules`: the 136→137 edits in the review record
  and `reference/contracts/plugin-data-handover.md` are consistent, and no
  stale "migration 136" reference to this change remains.

Verdict: OK to commit the merge.

## Second renumber (1 Dec, later)

Main then shipped `137_sales_tax_inclusive.sql`, so the still-unshipped
`137_plugin_handover_progress.sql` became `138_plugin_handover_progress.sql`
(SQL and checksum `e2c5f81e…` unchanged; main's 136 and 137 pins kept as
on main). `TestMigration138AddsProgressCount` starts from 137. The
`en/backups` topic hash (3726d663…) equals the sha256 of the unchanged
`web/help/en/backups.md`. Every "137" in the section above means this
migration's previous number.

## Third merge (1 Dec)

Merge of origin/main `c9570444f` (#2838: main-till receipts for replicas
ut-docs#3707, per-country retention ut-docs#3708) into `9975fe261`.
Reviewer: Opus 5.5 (merge built by the Sonnet Dev).

- **Conflict `internal/data/receipts_view_repo.go`.** Ours kept: public
  `ListReceiptViewRows(..., newestFirst bool)` with the fixed order consts;
  main's private `listReceiptViewRows(..., desc)` and its 6-arg wrapper
  dropped. The two ORDER BY texts are identical to main's
  (`datetime(s.created_at), s.id` / `datetime(s.created_at) DESC, s.id DESC`);
  WHERE, LIMIT/OFFSET and argument order are unchanged.
- **Replica sync (#3707).** The only change to main's
  `internal/data/sync_receipts.go` is `r.listReceiptViewRows(..., 0, maxRows+1, true)`
  → `r.ListReceiptViewRows(..., 0, maxRows+1, true)`: same SQL, same
  newest-first order, same `maxRows+1` cap. `sync_receipts_test.go` is
  byte-identical to main. No other caller of the private name remains.
- **sales.receipts.v1 without newest_first.** `argNewestFirst` defaults to 0
  → oldest-first const, which is main's text, so unchanged vs main.
- **core_views.go.** Auto-merge correct: `sales.receipts.v1` carries
  `argNewestFirst`; main's `sales.receipts.main.v1` (`argOffset`,
  `argReceiptLimit`, `runSalesReceiptsMain`) is present exactly as on main.
- **No lost lines.** Per file, the +/- lines of `diff(merge-base, HEAD)`
  equal those of `diff(MERGE_HEAD, index)`, and `diff(merge-base, MERGE_HEAD)`
  equals `diff(HEAD, index)`, for every file except the three intended ones:
  `receipts_view_repo.go`, `sync_receipts.go`, `web/help/img/manifest.json`.
- **manifest.json.** Surface hashes regenerated (incl. main's new
  `internal/pages/provides_resolve.go`). The working-tree copy has
  `en/backups` = `3726d663…` = sha256 of our `web/help/en/backups.md`, and
  `scripts/ci/run-docs-shots-guard.sh` passes on it (39 topics, 685 surface
  files). **Finding (fix before commit):** that last edit is not staged — the
  index still holds main's stale `b8ddfc1b…` (sha256 of main's backups.md),
  so committing the index as-is would fail the guard in CI. Fix:
  `git add web/help/img/manifest.json`.
- Ran: `go build ./...` OK, `go vet ./internal/data/` OK,
  `go test -count=1 ./internal/data/ -run 'Receipt|SyncReceipts|CoreView'`
  OK (60 tests passed).

Verdict: OK to commit once `web/help/img/manifest.json` is re-staged.
