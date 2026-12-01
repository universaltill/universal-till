# Review: status chip "N offline changes replaced" (ut-docs#7452)

- **Change**: the till now counts every catalogue upload the cloud answered
  `conflict`, meaning the cloud's row replaced the till's offline edit
  (ADR-0162). A manager sees an amber status-bar chip,
  "3 offline changes replaced". It links to the catalogue help topic and has
  a ✕ to hide it.
  - Count: `internal/catalogpull/push.go` `applyAnswers` writes this call's
    count in the same transaction as the answers.
  - Storage: `internal/data/catalog_conflicts.go`, with pass-throughs on
    `internal/settings`. Two per-till `cloudsync.catalog.*` settings keys, so
    nothing is LAN-synced and no migration is needed.
  - Chip: `internal/pages/catalog_sync_chip.go` serves
    `GET /ui/catalog-sync-chip` and `POST /api/catalog-sync-chip/dismiss`.
    The partial is `web/ui/partials/catalog_sync_chip.html` and the mount is
    in `web/ui/layouts/base.html`.
  - Also changed: `web/public/app.css`, `demo_mode.go` (GET allowed, POST
    denied) and `internal/auth/middleware.go` (the poll is a background, shell
    GET).
  - Strings: three `status.catalog_conflicts.*` keys.
  - Help: a bullet in `web/help/en/catalog.md`.
- **Roles**: BA, Architect, UX, Tester and the orchestrator ran on Opus 5.5.
  Dev and the fix round ran as Sonnet 5.5 subagents. The Reviewer was an Opus
  5.5 subagent, a different model from the author, and ran one round.
- **Pre-flight**:
  - Help topic: updated (`catalog.md`, first under "Good to know").
  - `make docs-shots`: n/a. The chip is empty in every capture, so no image
    changes. The surface hash and the `catalog` topic hash in the manifest are
    updated, and the commit carries `Docs-Shots-Unchanged: true`.
  - en.json: three keys, with `en.meta.json` (English only, ADR-0160).
  - `reference/`: n/a. There is no wire change; the `conflict` answer in
    `cloud-catalog-changes.md` is unchanged.
  - README: n/a.
  - RTL: logical properties only.

## Design decisions (BA/Architect, no owner notes on GitHub)

- **What counts:** one count per uploaded change answered `conflict`, not one
  per field.
- **Crash and retry:** a rollback drops the count together with the outbox
  marks, so a retry counts each change once.
- **When the chip hides:**
  - after 7 days with no new conflict, the same window as the handover state
    in #7444;
  - or when a manager taps ✕.
  - The dismiss clears the count only if no newer conflict arrived since the
    chip was drawn. Otherwise the chip is drawn again with the new count.
- **Who sees it:**
  - Only viewers allowed "settings", the same rule as the subscription chip.
    A cashier gets an empty 200, and their dismiss gets a 403.
  - A replica never uploads catalogue changes (`pullCloudCatalog` runs only on
    the main till), so the chip appears only on the main till.
- **Where it links:** there is no till-side list of these changes; the list
  is the conflict log in my. (#7447/#7450). The chip links to `/help/catalog`,
  whose bullet explains this and points there.
- **Offline-first:** a read error renders an empty chip. The chip is never a
  modal and never gates a sale.

## TDD

- `TestPushCountsEachConflictAnswerOnce` and
  `TestPushConflictRetryDoesNotDoubleCount` fail with only the `push.go`
  counting reverted ("stored conflict count = 0, want 3" and "count after the
  retry = 0, want 1"). They pass once it is restored. The reviewer re-verified
  this in a separate worktree.
- The Tester broke the code in 7 ways in a throwaway copy, and each break
  failed a test: no count, double count, cashier sees the chip, no 7-day
  window, cashier can dismiss, dismiss does nothing, the count is overwritten
  instead of added to.

## Findings

| # | Source | Sev | Finding | Disposition |
|---|---|---|---|---|
| T1 | Tester | Blocker | The new 60 s poll was missing from `backgroundPollPaths` and `shellGetPaths` in `internal/auth/middleware.go`. `TestEveryPollerIsClassified` and `TestShellRequestsAreBoardScoped` failed. Worse, the poll would have extended the manager's session every minute, so an idle till would never auto-lock (ut-docs#2901). | Fixed. |
| S1 | Reviewer | Should-fix | Dismiss deleted both keys unconditionally, in two statements. A conflict that arrived after the chip was drawn (up to 60 s earlier) was cleared unseen, and a push between the two deletes could leave a count with no timestamp. | Fixed: the ✕ sends the `last_at` it showed, and one transaction clears both keys only if that value still matches. Otherwise the chip is drawn again. |
| S2 | Reviewer | Should-fix | No test covered more than one upload call, so writing the cumulative `res.Conflicts` per call would have passed the suite. | Fixed: a test with `MaxChangesPerCall+1` conflicting edits. |
| N1 | Reviewer | Nit | The 403 and 500 answers had no body. | Fixed: the sibling localized-error helpers are used. |
| N2 | Reviewer | Nit | `invalidateCachedSetting` ran before commit. | Fixed: the in-tx add no longer calls it (it only ever handled the barcode key, so these calls did nothing), with a comment saying so. The new clear method calls it after its own commit. |
| N3 | Reviewer | Nit | `/help/catalog` has no anchor. | Accepted: help headings carry no ids (`internal/manual`). The bullet comes first under "Good to know", with the chip text in bold. |
| U1 | Tester | Minor | At 360 px the drawer clipped the text ("…repl…") because of the 70vw cap. | Fixed: the chip is sized to the drawer. |
| U2 | Tester | Minor | The ✕'s 44 px hit area reached about 4 px above the status bar. | Fixed: the hit area widens only along the bar. |
| N4 | Reviewer | Note | Every settings write bumps `sync_admin_version` through the migration-023 triggers. | Pre-existing, no action. |

Verdict: **ship after fixes** (Opus 5.5). The fixes were re-verified by their
own tests and the gate below.

## Verification beyond unit tests (Tester, driven run)

- **Setup:** the branch binary ran with login on, a manager, and the count
  seeded straight into SQLite.
- **Looked at:**
  - 1024×600 English, on the sale screen and Settings;
  - 1024×600 Persian (RTL: the chip mirrors, the digit shows as "۳");
  - 390 px with the drawer open, English and Persian.
- **What the run showed:**
  - The ✕ tap area is 44×44. ✕, status and Lock are all reachable, and
    nothing overlaps.
  - ✕ clears the count in the database, and the chip stays gone after a
    reload.
  - A cashier sees no chip, and their dismiss gets a 403.
  - No console errors.
- **Not looked at:**
  - German, because a fresh till has no language pack;
  - the dark theme;
  - real touch hardware or the on-screen keyboard;
  - a live conflict answer from the cloud;
  - the live 60 s poll and the 7-day expiry, which only the handler tests
    cover.
- **Gate:** `golangci-lint` reports 0 issues, and 202 of 204 build-job
  guards pass. The other two are local-only:
  - shellcheck is not installed here (the branch changes no `.sh` file);
  - the `catimport` tags are not fetched here (the branch does not touch
    `catimport/`).
- **Tests:** `go test ./...` is green apart from `internal/plugins`. That
  package timed out under machine load; it is untouched and runs in CI.

## Deferred

- Accepted limit of S1: the timestamp has one-second resolution, so a conflict that lands in the same second as the shown one is cleared with it. This needs no card: the next conflict draws the chip again.
