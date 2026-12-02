# Review: catalogue adoption + handover (ut-docs#7443) and catalogue sync chip states (ut-docs#7444)

- Date: 2026-12-01
- Branch: `feat/7443-7444-catalogue-adoption-till` (base origin/main 834a61f3a)
- Written by: Sonnet (Dev). Tester: separate agent (`temp/catalogue-adoption/test.md`, PASS-with-findings).
- Reviewer: Opus 5.5, one combined review of both cards (Fable unavailable until 2 Dec).
- Binding inputs: contract `reference/contracts/cloud-catalog-changes.md` 1.4.0 (ut-docs main, rules A1-A12),
  ADR-0162 §6 + amendment 2026-11-30, this repo's `CLAUDE.md`.

## What shipped

- `internal/catalogpull/adopt.go`, `adopt_http.go`, `handover.go`: the adoption upload (checkpointed keyset scan:
  tax codes, categories one depth per call parents first, items; ≤100 rows and ≤900 KiB per call; answers applied in
  one tx under `outbox.Suppress` with the checkpoint; stops per the contract's error table; `complete` with
  per-generation link totals; `FinishAdoption` = cache `cloud`, cursor 0, no resync prune), the plan-lapse handover
  (final pull until the feed's `409 catalog_master_till`, then outbox dropped and `mode_seen=till` in one tx), and A8
  (`AbortAdoption`). `base.go`/`catalogpull.go`: `refGen` so a reference is only a link of this upload.
- `internal/cloudsync/catalog_pull.go`: dispatch on cached mode × `mode_seen`; `409 catalog_master_till` from
  `/changes` or the feed runs the handover in the same tick.
- `internal/data/catalog_adoption.go` (scans, `DropOtherLinksOfLocal`, `CountByGen`, `CloudOutboxRepo.DeleteAll`),
  `catalog_conflicts.go` (`DismissCatalogNotice`, stamp-guarded), `internal/settings/settings.go` (forwarder).
- #7444: `internal/pages/catalog_sync_chip.go` + partial: one state pill (copying with progress / waiting / edit
  here again / N not copied) in front of #7452's conflict pill; ✕ only on handover/refused; settings reads only.
  10 English keys + meta; one help bullet in `web/help/en/catalog.md`; CSS.

## Findings

| # | Severity | Finding | Outcome |
|---|---|---|---|
| R1 (Tester F3) | **High (data loss)** | `AbortAdoption` cleared the outbox *before* the A8 final pull. The marks are what makes the field-wise apply keep a pending till field, so in the lost-`complete`-then-lapse case a till edit made during adoption was overwritten by the cloud's value from that pull (RED: price 300, want the till's 280), while the plain handover keeps it. Contract A8 says the till "runs the handover rule … (pending changes stay applied locally, never sent)", and ADR-0162 §6: "Outbox rows still pending stay applied locally … They are not uploaded." The till misread A8's sentence order as an execution order. | **Fixed**: `AbortAdoption` is now exactly `Handover` (pull with marks intact; `finishHandover` drops the outbox in the finishing tx). New test `TestAbortAdoption_PendingEditSurvivesFinalPull`; `TestAbortAdoption_FeedFailureRetries` now asserts the marks are kept after a failed pull (state stays `adopting`; they are only ever uploaded if the cloud says `cloud`/completes, which is correct since then they are real edits). Comments in `cloudsync/catalog_pull.go` and the cloudsync A8 test updated. |
| R2 | Medium (test gap) | Disabling the `refGen` guard in `base.go` (a kept link of an earlier period sent as a reference, against the contract's "the cloud_id an earlier answer gave, or null") survived every test. Reachable for an item whose category is below the scan's depth bound (never answered) but kept a link. | **Fixed (test)**: `TestAdopt_ReferenceNeverAKeptLink`; mutant now killed (`category_cloud_id "0b6f…c9c9", want null`). |
| R3 (Tester F1) | Low (UX) | The state pill's 1px border made a pill with a ✕ 2px taller (bar 33→35px at 1024x600). | **Fixed**: `box-shadow: inset 0 0 0 1px #475569` (refused: `none`). Measured with Playwright at 1024x600: state pill and conflict pill both 22.94px, `border-top-width: 0px`. |
| R4 (Tester F2) | Nit | #7452's CSS comment says the ✕ hit area "never rises above the bar"; the shared 44x44 `::after` reaches a few px above it at 1024x600, as the `.sb-cloud-sync-now` precedent does (nothing tappable there; statusbar-clear-of-content e2e green). | **Fixed (comment)**: the comment now says what the CSS does. |
| R5 | Low (robustness) | A persistent non-stop error from the adoption call (a `400`/`413`, e.g. one pathological row over the 1 MiB body, or a field an older cloud does not accept) is a `StatusError`: the till resends the same chunk every tick and the chip keeps saying "Copying catalog: N of M" with no waiting state. No data loss, sale path untouched, one request per tick. | **Accepted / deferred** (follow-up card: map repeated 4xx to the waiting state + back-off; split a single oversized row out as a local refusal). |
| R6 | Info | A8 wording: "clears its outbox … and runs the feed's final pull" reads as an order that contradicts its own parenthetical and ADR-0162 §6. | **Contract follow-up (wording only, no cloud behaviour change: the outbox is till-only)**: reword A8 to "runs the feed's final pull … then drops its outbox (pending changes stay applied locally through the pull, never sent)". |

Checked and found correct (no change): chunk order (tax codes → categories by depth, one depth per call → items;
the "one depth per call" break is pinned by `TestAdopt_OrderAndChunking`); crash resume (link + base + checkpoint in
one tx; re-send is idempotent on the cloud; complete-then-crash re-sends `complete`, idempotent); scan vs local edit
races (read in a read-only tx, no lock across the network; an edit between read and answer keeps its field via its
mark, base = `current` per A6; a row deleted between read and answer is skipped as `pending`, not resurrected; rows
touched behind the checkpoint go via the outbox, A1); A4 drop-other-links on created/linked/refused; A5 cloud
defaults + frozen-field usability; A7 (only the block and `complete` 200 write the cache); A9; A10 (404 → wait +
1h back-off); A11 (refused reset at scan start); A12. Dark by default: C=till,S=till sends nothing (T1 + three
Tester mutants); with the cloud switches off no store becomes `adopting`, and the adoption endpoints answer 404.
Sale path: nothing added; every write tx is ≤ one chunk; barcode resolution happens before the tx. SQL: all in
`internal/data`, parameterised. Memory: bounded per chunk (≤100 rows, ≤900 KiB; answers ≤8 MiB read bound).
Secrets: token never on an error/log (`TestHTTPAdopter`); logs carry kinds, counts and codes only. No file writes,
no cwd paths. Chip: settings reads only, cashier gets an empty 200 / 403, no `role="alert"`/`aria-live`, glyph
`aria-hidden`, ✕ has `aria-label`, logical CSS only (`guard-rtl-logical-css.sh` green), English-only keys with meta.
Dismiss keys are chosen server-side from a fixed switch (no form-controlled settings key).

Residual risk noted (not a finding): the new handover path also runs for a till caching `cloud` that gets
`409 catalog_master_till` from `/changes` or the feed. That is the contract 1.4.0 signal by design; it only occurs
once the cloud's handover switch is on (OWNER D2 order: till release first).

## Extra verification (Reviewer)

- `go build ./...`, `go vet` (catalogpull, cloudsync, data, pages, settings), `gofmt -l internal/`: clean.
- `go test -p 4 -count=1 -timeout 40m` on `internal/catalogpull`, `internal/cloudsync`, `internal/data`,
  `internal/pages`, `internal/settings`, after the fixes (gate result): catalogpull ok (183 s), data ok (71 s),
  pages ok (599 s), settings ok; cloudsync: only `TestChannelOrderVendoredSchemaIsCurrent` fails (pre-existing,
  base fails the same: the vendored `channel-order-v1.json` lags ut-docs, own card); every adoption/handover test
  in cloudsync passes. Log: `temp/catalogue-adoption/review-gate.log`.
- TDD re-verified in a throwaway `git worktree add` under `mktemp -d` (the 22 changed files copied in, removed
  afterwards), never in the shared tree:
  - R1: on the unfixed code `TestAbortAdoption_PendingEditSurvivesFinalPull` failed (`price 300 … want 280`) and
    `TestAbortAdoption_FeedFailureRetries` failed (`marks 0 … want 1`); re-adding the clear-first in the copy fails
    both again; restored → green.
  - R2: `refGen` guard disabled → `TestAdopt_ReferenceNeverAKeptLink` fails; restored → green.
  - Dev claim C2 (progress cap): `min(done,total)` → `done` → `TestCatalogSyncChip_Progress` fails ("510 of 480").
  - Dev claim A4: the drop-other-links call removed → `TestAdopt_StaleLinkNoDataLoss` and
    `TestReupgrade_KeptLinksAsHints` fail.
  - (`break` → `continue` on the depth change was an equivalent mutant: the keyset makes both skip the next depth.
    The Tester's M16b covers the real mix.)
- The Tester's mutation table (35 mutants, all killed after two test fixes) was read and not re-run.

## Pre-flight

Pre-flight: help topic `web/help/en/catalog.md` updated; `make docs-shots` deferred → Linux/cloud lane (macOS
harness refuses, ut-docs#4407; only manifest hashes of `app.css`, the partial and topic `en/catalog` move, no
pixel expected); `reference/` n/a (no page names the catalogue modes; Dev grepped); README n/a (no claim changed);
`en.json` keys → `en.meta.json` updated (English only); my./admin UI n/a (till only); ADR n/a (none needed, ADR-0162
§6 + amendment decide it); contract wording follow-up for A8 → card to file (R6); R5 → card to file.

## Verdict

**APPROVE with fixes applied** (R1-R4 fixed in the tree, R5/R6 deferred to cards). Before the PR: merge current
`origin/main` into the branch (the stale base makes `guard-core-neutral.sh` / `guard-deadcode-baseline-growth.sh`
fail identically on base), regenerate docs-shots in the Linux lane, then commit with the developer's identity.

## Deferred

- R5: adoption stalls quietly on a persistent 4xx (StatusError) — chip waiting state + back-off, oversized-row
  split. Backlog card.
- R6: contract `cloud-catalog-changes.md` A8 wording (pull first, then drop the outbox). ut-docs patch, no
  behaviour change on the cloud.
- Tester's open items: T18/T20 not written (covered by #6243 tests + T17; a sale during a real chunk needs the real
  cloud endpoint), German long-string check after Weblate, VoiceOver, real touch hardware.
