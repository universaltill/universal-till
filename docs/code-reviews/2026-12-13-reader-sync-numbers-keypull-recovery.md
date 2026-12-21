# Code review: reader, sync, order numbers, key pull, recovery (2026-12-13)

Branch `fix/reader-pay-button-label`. Code by Sonnet 5.5 agents; the local gate
(2026-12-13) was green before this review. Combined Reviewer of the 2026-12-13
ship: a different model (Fable 5.2), reading the diff against `origin/main`,
reverting fixes to see the tests fail, and re-running only the touched packages.
The combined Tester's report (debug till on a Mac, stub cloud) was triaged here.

**Verdict: APPROVE WITH FIXES (all fixed on the branch, commits below).** Two of
the fixes were real defects in the money-adjacent and data-safety paths (duplicate
order numbers, an interrupted swap that could boot an empty database).

Pre-flight: review record updated (this file); `web/help/` topics updated
(order-status, payments, recovery, customers, designer, sell) and
`web/help/img/manifest.json` regenerated, plus one surface hash refreshed in this
review (journal partial, no pixel change); `en.json` keys with
`web/i18n-meta/en.meta.json` updated (English only); release note
`web/release-notes/en/v0.41.0.md` updated; migrations 158 to 160 appended and
pinned in `shipped_migrations_test.go` updated; cloud mirrors
(`docs/till-settings-registry.json`, `shop-type-defaults-matrix.json`,
`shop-template-classes.json`) updated and re-pinned in the ut-cloud branch
`feat/provider-key-pull`; `README.md` n/a (no platform or plan claim changed);
ut-docs `reference/` page for order numbers deferred (ADR-0259 is Proposed, PR
8197); ADR index n/a (ADRs 0257, 0258, 0259 are open ut-docs PRs).

## What shipped (17 commits on origin/main)

- Reader app: Built-in reader pay sublabel, item photo upload gating and camera
  message, no on-device background removal on the reader, survive a dead WebView
  renderer (MainActivity `onRenderProcessGone` + `restartApp`).
- Sync: item thumbnails mirror to replicas; photos taken on an additional till go
  to the main till (migrations 158 and 159, `/api/sync/item-photo`).
- Orders (ADR-0259): one shared order-number sequence issued by the main till,
  letter numbers offline (migration 160, `/api/sync/order-no`).
- Journal and customers: customer on every sale, filter by customer, purchases
  link; receipt designer "Print the customer" block; country dropdown falls back
  to the built-in list; category photos shrink to 1024px.
- Key pull (ADR-0258, #8179-#8181): the till pulls and uploads a paid shop's
  Stripe and SumUp keys (`internal/keypull`, `internal/pages/key_pull.go`).
- Recovery (ADR-0257, #8151-#8153): migrate on a copy, verify, swap in, repair by
  re-import; calm recovery page, no Retry button, no "delete the data" advice.
- Pinned by ut-cloud (generated, not hand-edited): `docs/till-settings-registry.json`,
  `docs/shop-type-defaults-matrix.json`, `docs/shop-template-classes.json`.

## Gate fixes made on the branch

gofmt (4 files); fixed-date fixtures; reviewed `core-neutral:allow` markers in
`keypull.go`; `cloud.provider_key_upload_optin` classified shop-wide;
`StatusNoTillKey` exempted from the settings-key scan; three goroutines now
`defer logging.RecoverAndLog`; tests updated (mobile boot-failure test now uses a
newer-app ledger because drift self-repairs; reader sync-route guard registers
item-photo and order-no; address form expects the built-in country list;
items-demotion goldens regenerated for the photo-upload button; cutout e2e spec
expects the disabled Upload Image button); docs-shots manifest regenerated in
`ds-gen` (all PNGs byte-identical) plus a surface-hash refresh.

## Findings

Severity, then what happened to it. Commit ids are on this branch.

- **F1, high, money-adjacent, FIXED (9e2a0ae22).** Duplicate order numbers. The
  main till's LAN route (`POST /api/sync/order-no`) called
  `IssueLocationDisplayNo` with no transaction, so the read of the counter, the
  pick and the write could interleave: two tills asking at once, or a till asking
  while the main till completed its own sale, were given the same number, and a
  retry racing its first ask could get a second number. The issuer now opens its
  own write transaction when the caller has none. Test
  `TestIssueLocationDisplayNo_ConcurrentAsksNeverShareANumber` failed before the
  fix ("number 2 was given to both sale-1 and sale-2").
- **F2, medium, FIXED (9e2a0ae22).** Two sequences in one shop. A sale with no
  register, or a register with no location, used the series `loc:` while a
  register with a location used `loc:<id>`, each starting at 1. A shop whose
  registers name exactly one location now has one sequence (test failed before:
  "got 1 1 2").
- **F3, low, bounded-cache rule, FIXED (9e2a0ae22).** `order_no_issued` grew by one
  row per sale for ever. Rows older than 7 days are dropped at issue time.
- **F4, high, data safety, FIXED (95ad986ec).** Interrupted swap. Between the two
  renames the live path is empty; `openRaw` creates a missing file, so any opener
  that runs before the recovery leaves a fresh database there. The recovery then
  saw "a file exists", dropped the journal, and the till would have started on an
  empty database (the shop's data still in quarantine, but nobody told). The
  journal state now decides: verified file and quarantined file both present means
  the swap is half done; the verified file takes its place and the stray file is
  kept in `quarantine/stray-*.db`. Test
  `TestMigrateOnCopy_InterruptedSwapWinsOverAStrayFreshFile` failed before
  ("sales = 0").
- **F5, medium, data loss in repair, FIXED (95ad986ec).** The re-import copies the
  columns both files share. A column of a sales or tax table that this build has
  no place for was dropped silently and the verifier (common columns only) passed.
  ADR-0257 decision 2 says such a difference stops the repair: it now does, the
  live file stays byte-identical (test failed before: "the repair dropped a sales
  column without stopping").
- **F6, medium, security of the key pull, FIXED (b2ea0b807).** After a key was
  typed on the till, `Upload` posted the value to the cloud before the till knew
  the pull was switched on there. The switch ships off until Legal signs, so the
  key left the till only to be refused. A paid shop's till now asks first (names
  and a version) and uploads only after a 200 pull answered none or not_set
  (`TestUploadNeverSendsTheKeyWhileTheCloudIsOff`). A free shop that opted in
  still uploads directly (its own explicit choice; the cloud answers 402 today).
- **F7, low, cwd-relative write in a test, FIXED (072fdacaa and the commit that
  carries this line).** `data/public/assets/items/itm1/thumb.png` was committed:
  `TestSyncPushItemPhotos_DeliversToTheMainAndWaitsOffline` set `UT_DATA_DIR`,
  which `paths.Data` does not read (it follows `paths.Init`), so the main-till side
  of the test stored the photo under the working tree's `data/` on every run. The
  file is removed and the test now uses `useTempDataDir`; a run leaves the tree
  clean.
- **F8, medium, ACCEPTED, deferred.** Quarantine grows by one full database copy on
  every update that carries a migration, and is never pruned (ADR-0257 decision
  6). With near-daily releases a small device fills up. Needs an owner decision:
  a retention rule for copies whose outcome is "migrated" (verified, healthy),
  keeping "repaired" ones.
- **F9, medium, ACCEPTED, deferred.** A repair after a failed candidate skips the
  data steps of the pending migrations: the fresh database has the new columns,
  the old rows carry defaults, not backfilled values. Safe (nothing lost, sums
  equal) but a migration that backfills must be re-run or declared.
- **F10, medium, ACCEPTED, deferred.** The verifier compares row counts and numeric
  sums (overall and per day) of the sales and tax tables; text columns
  (`receipt_no`, `display_no`, timestamps) are not compared, and tables outside
  the immutable list are not verified at all. ADR-0257 asks for hash-equal with
  per-migration exemptions; without the exemption mechanism a strict check would
  turn every legitimate backfill into a repair.
- **F11, low, ACCEPTED.** An additional till that cannot reach the main till waits
  up to 1.5 s before every sale (ADR-0259 decision 4 as written). Using the link
  state to skip the ask while the link is known down is a follow-up.
- **F12, low, ACCEPTED.** The shared sequence starts the moment the last till
  reports the capability, which can be mid-day (ADR-0259 open question 4 prefers
  never mid-day). Numbers stay unique (held numbers are skipped).
- **F13, low, ACCEPTED.** Help topic `order-status` describes the shared 1 to 999
  sequence; a shop with a single till still counts 1 to 99 (ship-log deviation a).
  One sentence to add with the next docs-shots run.
- **F14, low, ACCEPTED.** The receipt designer's sample customer ("Sam Taylor, 12
  Example Road") is a Go literal, like the existing sample staff suffix; made up,
  not a real person, not translated.
- **F15, info.** Journal: the customer name is shown to every role that can open
  the journal and can be searched by name; the link to the customer page needs
  `data_management`. Cashiers already attach customers at the sale, so no new
  exposure class, but it is a wider read than before.

Checked and found sound: the receipt number path is untouched (no diff in the
receipt allocator; kiosk `C-` numbers keep their own code); letters never equal a
plain number or a `C-<n>`; an unknown prefix reads as till 1, never an empty
letter; migrations 158 to 160 are new files with pinned checksums; item photo
sync mirrors thumbnail rows only, prunes only thumbnail rows, and neither prunes
nor replaces a row whose photo is still in the outbox (the outbox row is deleted
by its `created_at`, so a newer photo queued meanwhile stays); the photo route
validates the item id and re-prepares the image; every new file path goes through
`paths.Data` or the database's own folder, with `os.MkdirAll` before the write
(`repair/`, `quarantine/`); no `showModal`, no native confirm, no physical CSS in
the new markup; key pull logs carry path and status only; the pull runs outside
the sale; no real shop or person name in fixtures; no secret literal.

## Tester report triage (temp/tester-report-2026-12-13.md)

- **A (B3), receipt numbers jump after a silent repair: NOT a repair defect, pinned
  by a test (95ad986ec).** Reproduced with the branch binary: a ledger drift
  repaired in the same data folder logs no "backup restored" line and the next
  receipt continues. The repair copies `number_series`, the install id and the
  host tag unchanged and writes no number-jump marker. The jump the Tester saw
  came from copying the database into another data folder: that is the
  restore-onto-a-new-install rule (ut-docs#6294, #5068, #6907), which fires with
  no repair at all (reproduced: database copied alone, ledger intact, "receipts
  continue at 000010001"). `TestMigrateOnCopy_RepairOwesNoNumberJumpAndKeepsTheCounters`
  pins it. A genuine restore of an old backup still jumps; that code is untouched.
- **B (B1), same file name printed twice: FIXED (95ad986ec).** The warning now
  prints both checksum prefixes when only the content differs.
- **C (B2), Enter in the journal search drops the filters: FIXED (f2d9c3be8).** One
  attribute on the filter form (pre-existing on main). Not driven in a browser by
  this review.
- **D, the on-screen receipt has no customer block: as built, print only.** The
  setting is "Print the customer (name and address)" and only the paper document
  (`buildReceiptDocIn`) reads it; `renderReceipt` (the sell screen's receipt and
  its browser print copy) does not. The ship log lists it as not done, not as a
  decision. Deferred: decide whether the browser print copy should carry it.
- B4 (customer search takes 1 to 2 s): not measured, deferred.

## Verification

- Reverted and re-run by this review: the F1 to F5 tests were written first and
  seen failing on the branch as it was; the F6 test fails with the fix reverted in
  a throwaway worktree ("the key left the till"); the Tester's A was reproduced
  with the branch binary in scratch data folders.
- `go test ./internal/db/ ./internal/data/ ./internal/keypull/ ./internal/pages/
  ./internal/ui/ ./internal/pos/ ./internal/httpx/` after the fixes: all seven
  packages pass (db 228 s, pages 485 s).
- Guards re-run: fixed-dates, core-neutral, data-access, mail-addresses,
  help-topics.
- `gofmt -l internal/` empty; `go vet` on db, data, keypull clean;
  `scripts/ci/guard-docs-shots.sh` green after the hash refresh.
- Not done by this review: Playwright, a real two-till run, Android on a device,
  RTL and dark-theme looks, a 200 "set" pull against a real cloud.

## Deferred (cards to file)

1. Quarantine retention for verified "migrated" copies (F8), owner decision.
2. Repair: run or declare the data steps of skipped migrations (F9); table
   manifest with a CI test; text-column and non-immutable-table verification with
   per-migration exemptions (F10).
3. Order numbers: skip the ask while the link is known down (F11); start only at
   a day boundary (F12); help sentence for a single-till shop (F13); a Settings
   entry for the 1.5 s timeout; an end-to-end two-till sale test.
4. Key pull: free-shop opt-in has no Settings entry; clearing a key on the till
   does not revoke it in the cloud; version coordination with the cloud's Stripe
   and SumUp versions (ut-cloud record, F4 there) before the switch goes on.
5. Customer block on the browser print copy (D); photo from a till does not reach
   the cloud copy (ship log); customer search latency (B4).
