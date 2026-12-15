# Review: backup key card, counsel follow-ups F4, F6, F7, F8 (ut-docs#7607)

Branch `fix/7607-backup-key-card-f4-f8`. Routine `:41` (`lane:cloud-41`), 2026-12-07.
Card: ut-docs#7607 (epic #7175). Source: counsel record
`docs/code-reviews/2026-11-28-mac-bugs-7200-legal.md`, rows F4-F8.

## What shipped

Settings → Backups → Cloud backups card (`web/ui/partials/backup_cloud_card.html`,
`internal/pages/offsite_backup_api.go`, `internal/pages/backup_copy_chip.go`):

- **F4, pending.** Choice On without a confirmed cloud copy (`backup.offsite.copy_held`
  not "1") shows new `backup.cloud.key.status_on_pending` (`data-pending="true"`);
  `privacy_copy` now needs a held copy, not just choice On.
- **F6, plan lapse.** `held`, `hasKey` and the choice are read for every main-till card,
  entitled or not. A not-entitled card shows new `backup.cloud.privacy_copy_lapsed` when
  the cloud may hold a copy (held, or choice On — review R2). Unpaired and additional
  tills still get the empty 200 before anything is read.
- **F7, privacy split.** `backup.cloud.privacy` is removed and replaced by
  `privacy_restore` (the shop owner is sent the restore email) and `privacy_key_here`
  (only with a key on this till and outside `needs_link`).
- **F8, blocked + undecided.** The changed `backup.cloud.key.blocked` line shows instead
  of the ask; new `backup.cloud.key.blocked_uploads` follows it only with a key and
  outside `needs_link`; `offsiteKeyUnasked` returns false while `escrow_blocked`, so no
  "Backup key choice" chip.
- Strings: English only, all `review: legal` in `en.meta.json` (ADR-0160).
- Help: `web/help/en/backups.md` Cloud backups section rewritten to match (No button
  label, owner email, pending, blocked, lapse; conditional wording per review R1).

## Process

- BA + Architect + UX design in one Opus 5.5 pass (budget-driven merge of three phases;
  notes kept with the card run).
- Legal: independent Fable 5.2 counsel pass on the drafted strings (`Skill(legal)` §6):
  C1 High/low — the cloud lapse sweep (`ut-cloud internal/tillbackup/sweep.go`) skips a
  store with no `LastSuccessAt`, so a key copy may never be deleted; the 30-day deletion
  promise was therefore dropped (fallback B: "the owner can delete the copy on
  my.universaltill.com"). C2-C6 redrafted, C7 help lines fixed, C9/C10 accepted.
- Dev: Sonnet 5.5, TDD (each new test failed first for the stated reason).
- Tester: Opus 5.5 — PASS. 16/18 mutants killed (M3 harmless; M9 closed by adopting its
  states-matrix test). 96-state matrix (entitled × blocked × choice × held × hasKey ×
  needs_link) passes. 24 screenshots (pending, blocked+undecided, lapsed+held, off+held,
  blocked+needs_link) at 1024x600 and 360x740, light and dark, RTL for two states,
  rendered through the real handler with the till's CSS; 6 read by eye. Not looked at:
  the running Settings page (nav rail, status bar, htmx swap), German/Persian text,
  1280x800, focus order.
- Reviewer: Opus 5.5 (code by Sonnet 5.5) — approve after fixes. TDD re-verified by
  reverting each production change in a separate worktree (chip, pending, held, hasKey,
  template): every test failed for its claimed reason, then passed restored.

## Findings

| # | Sev. | Finding | Disposition |
|---|---|---|---|
| R1 | Low | Help said a lapsed card always mentions the key copy | Fixed: conditional |
| R2 | Low | Lapse while pending showed no disclosure | Fixed: held or choice On |
| R3 | Low | Pending says "with its next cloud backup" while needs_link/refused | Accepted: literally true, safe side |
| R4 | Low | No test pins the empty 200 for unpaired/additional tills with held + key | Fixed: test added |
| R5 | Nit | Help ignores the up-to-a-day lag before an unblock is seen | Accepted |
| R6 | Nit | `privacy_key_here` on a lapsed card says "encrypts copies" | Accepted |
| M9 | Low | No test for `privacy_copy` hidden while blocked + held | Fixed: matrix test |
| D1 | — | Design table vs template: "Save your key" on a lapsed card (pre-existing) | Line on epic #7175 |
| D2 | — | Blocked + needs_link still offers link/new-key buttons (pre-existing) | Line on epic #7175 |

Deferred: F5 (`any_wrapped` across key generations, ut-cloud first) and counsel C1
(ut-cloud lapse sweep) are lines on epic #7175. Owner questions from counsel (second
factor wording, lapse email naming the key copy, blocked-flag staleness) are on the card.

Pre-flight: help topic updated (web/help/en/backups.md); docs-shots n/a (the docs-shots
till is unpaired, so the cloud card renders empty); reference/ n/a (no reference page
describes the card strings); README n/a; en.meta.json updated (6 keys review legal,
removed key's meta dropped); translations n/a (Weblate, ADR-0160); follow-ups → epic
#7175 lines (F5, C1, D1/D2).

## Verdict

Approve after fixes; fixes applied and re-tested. Changing live legal text needs the
owner's OK (as on #7200): the card goes to Admin Review with that question after merge.

AI review, not legal advice; residual risk accepted by the owner on ut-docs#7607
(pending owner sign-off).
