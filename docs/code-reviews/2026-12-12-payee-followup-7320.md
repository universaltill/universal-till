# Review: payee follow-ups from the #7306 review (ut-docs#7320)

Date: 2026-12-12 · Branch `fix/7320-payee-followups` · complexity:medium (re-sized from easy at claim)
Built by Sonnet (Dev, two rounds); reviewed by Opus 5.5 in fresh contexts (different model), two rounds.
Docs first: ut-docs#8139 (`reference/contracts/tips-suggest.md`).

## What shipped
- **Payee card queries (F10):** `ManagedPayees` runs a constant 3 statements
  (`ListUsers`, ledger-named payee ids, `payee_kept_local` marks) instead of two
  counts per payee. `internal/data/payee_ledger.go`: one query over payee
  `users` rows with an `EXISTS` pair on `worker_allocations` /
  `worker_allocations_archive` (covering-index lookups, checked with
  `EXPLAIN QUERY PLAN`).
- **Migration 149:** `idx_worker_allocations_archive_cashier` on
  `worker_allocations_archive(cashier_id)`; checksum pinned.
- **Removed payees on followers (ADR-0063 amendment 1, "Payouts are per
  till"):** `sanitizeBundlePayees` drops an incoming row whose username is
  exactly `payee:~<id>` when this till's ledger (live + archive) never names
  it; the existing prune then deletes a landed copy and clears its kept mark.
  Only removed-payee ids are checked (no removed row → no ledger query), in the
  apply transaction; a read error aborts the apply before any delete. Landed
  shells on existing followers go on their first bundle pull after the upgrade
  (bundles are full-table dumps), so no backfill migration.
- **Worker filter (tips and yuzde usulu tabs):** lists a payee only if this
  till's payouts name it; till users unchanged; the payout form's worker list
  unchanged. A ledger read error logs and lists everyone.
- **Payee card UI:** Correct-name input prefilled with the current name; an
  unchanged or empty name sends nothing; per-row aria-labels name the worker
  and start with the visible text (three new en keys with `{name}` via `TM`);
  `reports.tips.payee_correct_name_label` removed; `ListUsers` /
  `ManagedPayees` errors logged and shown as a role=alert line
  (`reports.tips.payee_manage_load_failed`) instead of being swallowed.
- **Help:** `web/help/en/reports.md` paragraph + `img/en/reports-payees.png`
  (new `reports-payees` docs-shots recipe); only that PNG and `manifest.json`
  changed. `reports.png` not regenerated: only prose of that topic changed and
  it does not show the payee card.

## Findings
Round 1 (Opus): approve, one should-fix.
1. **Should-fix, fixed:** the first `ledgerNamedIDs` scanned the whole ledger
   (`UNION` of both tables) twice per Tips render and inside the bundle apply
   (write lock held), ~60 ms at 1M rows on a laptop. Replaced by the indexed
   `EXISTS` form above; round 2 verified identical results and index use.
2. Nits: subtest "e" (ChangedUserIDs) cannot fail since payee rows are skipped
   there anyway (kept as documentation); the e2e no-request check was weak —
   now waits and asserts zero name requests; Yuzde tab still ignores a
   `ListUsers` error (deferred, below).
3. Changing the two pre-existing tests (F5, `TestRemovedPayee_BundleCarriesCodeAndMarker`)
   was legitimate: both asserted the old behaviour this card fixes (a removed
   payee landing on a till that never paid them); their follower now has its
   own payout and the anonymised row is still asserted.
Verified safe: the drop never touches a join-kept row (exact marker only), a
non-payee with that id, or a row this till paid (archive included);
`cashier_id` is NOT NULL in both tables; nothing cascades from `users`;
names are HTML-escaped in `value=` and `aria-label`; logs carry no names.
Concurrency: the payout handler re-checks the cashier row inside its own tx,
so a payout racing the prune is refused or keeps the row.

UX gate (§7): PASS; nits applied (retry text says "Reopen the Reports tab"
— a kiosk has no reload; help says the Worker filter lists a payout-only
worker after a payout on this till; clearer removed-worker sentence).
Not checked by UX: 360 px, German render, touch hardware.

## Verification
- TDD: each new test failed first (query count 4/53 → 3/3; plain scan →
  index in the plan; apply tests a/b/b2; page tests; e2e red on base
  96cf9540 with "Expected 'Prefill Payee …' Received ''").
- Tester (separate agent): mutation of the grouped query, bundle drop, Worker
  filter, prefill, aria-label and error line each turned its test red; driven
  run on the real till with payees `Zed "Quote" <b>Paid` (paid) and
  `Unpaid Una`: inputs prefilled and escaped, distinct labels, filter shows
  the paid payee only. golangci-lint 0 issues; i18n, i18n-meta, help, docs-shots,
  migrations, showModal, confirm, RTL, fixed-dates, card-data, data-access guards pass.
- Full `go test ./... -race`, Playwright shards, locale audit: PR CI (local
  full `internal/pages` runs did not finish in this container).

## Deferred
- fa/tr `multitill.png` drift named on the card: generated images with
  unrelated render drift; translated help never changes in a code PR. No change.
- Other ignored errors on the reports page (Yuzde tab `ListUsers`): a line on
  epic ut-docs#3691.

Pre-flight: help topic updated (en + screenshot); reference docs updated (ut-docs `reference/contracts/tips-suggest.md`, #8139); README n/a (no claim changed); i18n updated (4 en keys + en.meta, 1 removed); mirrors n/a (no cloud-mirror file); review record updated (this file); follow-up: one line on epic #3691.
