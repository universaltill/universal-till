# 2026-12-02 — FS-2a: widened LAN-sync journal quarantine and strike rule, shipped dark (ut-docs#7597)

Pre-flight: ADR-0065 amendment 2026-12-02 and contract row 1.15.1 (ut-docs, same card); migration 169 (renumbered 162→169 on merging main); four `en.json` keys with `en.meta.json` metadata (English only, other languages via Weblate); no `web/help/` change while the switch is dark (revisit with FS-2b or when the owner enables it); README unchanged; no ut-cloud change (no mirrored struct touched, the switch is not a typed-registry key).

## Decision: ships dark, enabling is the owner's

The per-till setting `sync.journal_quarantine_widened.enabled` is OFF by default. OFF is today's behaviour: same 422s, no new table writes, no Problem. **Turning it on in any real shop is the shop owner's decision**; this card does not take it and no pipeline step flips it.

## Change

- `pos.ErrInvalidSaleInput`: every pure-input refusal in `CompleteSale` before its transaction opens is wrapped (message text unchanged, `errors.Is` works). Stock, receipt allocation and database errors are never wrapped; `ErrVoucherOvertender` and `ErrDuplicateVoucherPayment` keep their own classification.
- `applyJournal` (switch ON only): an unreadable `created_at` and `ErrInvalidSaleInput` (entry-intrinsic shape) quarantine that one entry at first sight and the batch continues, but at most 3 per till per rolling hour (the breaker; later ones go through the strike rule, 422 + Problem). A currency mismatch and a payment-coverage shortfall (`pos.PaymentsShortError`, not wrapped) depend on the main till's state, so they go through the strike rule too. Any other non-transient error is counted per sale id in `sync_journal_failures` (written after `CompleteSale` has rolled back, never inside its transaction) and quarantined as `repeated failure on replay` once it has failed 10 times over at least an hour. Empty `id`/`receipt_no`/`sale_type` stays a whole-batch 422.
- A currency-mismatch sale is never converted; when set aside it is kept for a human under "currency differs from this shop's currency". A failed quarantine insert answers 422 and keeps the failure row (switch ON only).
- Keyed Problem `sync.journal_entry_failing` opens on the first counted failure and resolves when no failure row is left, or on the next request once the switch is off.
- `sync_journal_failures` rows go with their till (`TillsRepo.DeleteTill`) and are pruned 30 days after their last failure; housekeeping gets a retention row only (it never touches the database).

## Not in this card

FS-2b (manager "Try again" on a quarantined entry), currency conversion, replica changes, any settings UI for the switch.

## Round 2 (2026-12-15): Fable review findings F1-F8

| Finding | Outcome |
|---|---|
| F1 HIGH | Done. `PaymentsShortError` is no longer `ErrInvalidSaleInput`; currency mismatch and coverage shortfall go through the strike rule (`strikeJournalFailure` takes the stored reason). New per-till breaker (`quarantineFirstSight`, `CountJournalQuarantinesSince`): more than 3 first-sight quarantines per till per rolling hour route further ones to the strike rule. No migration (reads the existing `till_id`-indexed table). |
| F2 MEDIUM | Done. `quarantineJournalEntry` returns its error; widened callers answer 422 and keep the failure row; OFF/legacy ignore it as before. |
| F3 MEDIUM | Half done. `isTransientReplayError` widened (busy, locked, interrupt, I/O, full, closed, `sql.ErrConnDone`). Wall-clock/RTC is an enabling condition in the ADR, not code. |
| F4a | Done. `TestStrikeAgeWithoutAttemptsDoesNotQuarantine_7597` (fails under the mutation `attempts >= 0`). |
| F4b | Deferred (owner scoped F4a): a permanent DB-trigger rollback probe is a follow-up before enabling. |
| F5 | Done. An open Problem with no failure row resolves on the next request. |
| F6 | Done. One `journalFieldProblems`; an empty reason answers 422. |
| F7 | Done. `applyJournalWith(..., widened)`; the switch is read once per request. |
| F8 | Done in ut-docs: ADR-0065 amendment revised with the F1 caveat and conditions for enabling (FS-2b shipped, reliable main-till time, owner decision). |

## Round 2 review (2026-12-15)

Fable (independent reviewer): APPROVE WITH FIXES. Tester: PASS, 23 of 26 mutants killed.

| Finding | Resolution |
|---|---|
| H1 "sale requires at least one payment" still `ErrInvalidSaleInput` | Fixed. New typed `pos.NoPaymentsError` (same text), exempt from the wrapping like `PaymentsShortError`; case moved out of the invalid-input test; pages test `TestNoPaymentsGoesThroughStrikeRule_7597` shows a zero-payment sale that re-derives above 0 is struck, not quarantined at first sight. ADR point 1 reworded. |
| M1 strike rule's own residual risk | Documented in the ADR residual risk: a wrong `store.currency` or a replay bug sets aside one valid sale per till per hour after the threshold. |
| M2 F4b not in enabling conditions | Added as condition (c) in the ADR. |
| M3 quarantine insert failure invisible | Fixed. First-sight and widened-allowlist paths keep the 422 and now record a failure row and open the Problem (best effort, `noteQuarantineWedge`); ADR point 3 states it. |
| L1 stale failure rows keep Problem open | Deferred (low; restart clears it). |
| L2 quarantined sale never retried while ON | Deferred; documented in contract row 1.15.1, FS-2b is the way back. |
| L3 breaker on wall clock | Named in ADR condition (b). |
| L4 doc nits | Contract "Last updated" set to 2026-12-15; the ut-docs branch is `docs/7597-adr0065-widened-quarantine-2`, the PR opens from it. |

Tester verdict: PASS (23/26 mutants killed). Survivors: M3e (fail-closed breaker on a count error untested; low, deferred), M4c (insert failure on the widened allowlist branch untested; now covered by the "widened allowlist" subtest of `TestQuarantineInsertFailureAnswers422AndKeepsFailureRow_7597`), M9a (`>=` vs `>` boundary of `CountJournalQuarantinesSince`; low, deferred). F4b (permanent DB-trigger rollback probe) stays deferred, now an enabling condition.

Race note: `TestSyncPullTick_LinksTransportErrorSkipsAdminGet_8088` has a pre-existing data race that arrived from main (merge 488f35f3, #3012), not from this card; it needs its own card. Race runs of `internal/pos`, `internal/housekeeping`, `internal/data` and the 7597-scoped `internal/pages` subset are clean.

## Round 3 (scoped re-review, 2026-12-22): H1 and M1–M3 fixes, FS-2a (ut-docs#7597, universal-till#3075)

Reviewer: Opus 5.5, independent (builder was a different model). Worktree `wt-7597-review`, detached at PR head `ee901bcaa`; diff `git diff origin/main...HEAD`. Scope: round 2's H1 and M1–M3, the money/data-loss angle on the H1 area, high-severity issues spotted in passing. This is not a full third review round.

**Verdict: APPROVE.** H1 and M1–M3 are fixed, and the fixes add no new defect. One medium finding (N1) affects the ADR wording and the enabling conditions, not the code. It does not block merging while the switch ships dark, but it should be settled before the owner turns the switch on.

### Round 2 findings, re-checked

| Finding | Status | Evidence |
|---|---|---|
| H1 "sale requires at least one payment" was `ErrInvalidSaleInput` | **Fixed** | `internal/pos/sales.go:829`: `netPayments` returns `NoPaymentsError{Total}` with the same text. `sales.go:1163-1169`: `CompleteSale` returns `PaymentsShortError` and `NoPaymentsError` unwrapped (checked with `errors.As`). All other `checkCoverage` errors are wrapped as invalid input. With the switch ON, `NoPaymentsError` falls to `strikeJournalFailure(..., reasonRepeatedFailure)` (`internal/pages/sync_sales.go` near line 743). |
| M1 strike rule's own residual risk undocumented | **Fixed (docs)** | ut-docs branch `docs/7597-adr0065-widened-quarantine-2`, ADR-0065 "Residual risk", item (2): a wrong `store.currency` or a replay bug sets aside about 1 valid sale per till per hour. |
| M2 F4b missing from the enabling conditions | **Fixed (docs)** | Same ADR, "Conditions for enabling", item (c). |
| M3 quarantine insert failure invisible | **Fixed** | `noteQuarantineWedge` is called on the first-sight path (`quarantineFirstSight`) and on the widened allowlist path. Both keep the 422, record a failure row and open the `sync.journal_entry_failing` Problem. The strike path keeps its existing row and Problem. The OFF path is unchanged: the error is ignored and the answer stays 200. |

### Verified by running (`TZ=UTC`, targeted only)

- Baseline: `go test ./internal/pos/ -run 7597` passed; `go test ./internal/pages/ -run 7597` passed.
- **H1 mutation A.** `netPayments` changed back to `errors.New("sale requires at least one payment")`, which is then wrapped as invalid input.
  - `TestCompleteSale_NonValidationErrorsAreNotInvalidSaleInput_7597` failed: `sales_invalid_input_7597_test.go:146: no payments: err = sale requires at least one payment`.
  - `TestNoPaymentsGoesThroughStrikeRule_7597` failed: `applied=false reason="invalid sale input on replay" err=<nil>`. The sale was quarantined at first sight, which is exactly the H1 bug.
  - Restored: both tests passed.
- **H1 mutation B.** `NoPaymentsError` kept, but the `errors.As(err, &np)` exemption in `CompleteSale` disabled. `TestNoPaymentsGoesThroughStrikeRule_7597` failed the same way. Restored: passed.
- **M3 mutation.** Both `noteQuarantineWedge(...)` calls removed. `TestQuarantineInsertFailureAnswers422AndKeepsFailureRow_7597/first_sight` and `/widened_allowlist` failed; `/strike` and `/switch_off` still passed, as expected. Restored: passed.
- `git status --short` is empty after every mutation (tree left clean).

### Money and data-loss angle (H1 area): read, not run

- **Can a sale that was really paid be quarantined at first sight?** I walked every `invalidSaleInput(...)` call site and every `computeSaleTotals`, `validateLine` and `netPayments` error. Each one checks only the entry's own fields, and none reads main-till state.
  - Location: `ResolveStockLocationID` falls back to `EnsureStockLocation`, so it never returns empty. "location_id is required" therefore cannot be caused by the main till's mapping.
  - Order-type lookups only change `OrderType`, never the totals.
  - Errors that depend on the re-derived total are all kept out of first sight: `PaymentsShortError`, `NoPaymentsError`, `ErrVoucherOvertender` (excluded in `invalidSaleInput`) and `ErrDuplicateVoucherPayment`.
  - Exception: version skew (N1 below).
- **Can a bad entry wedge the journal forever with the switch ON?** Only when the quarantine insert itself keeps failing (422 every time, with a Problem; this is by design), or when an error matches `transientReplayMarkers`. Transient errors are never counted, so a deterministic error whose text contains "interrupted" or "disk I/O error" would wedge forever with only a log line and no Problem. I found no such deterministic error in the replay path, but I did not search exhaustively.
- **Does anything change with the switch OFF?**
  - Error text is unchanged, and `pos_api.go:1368` still matches "do not cover total" on the same text.
  - `invalidJournalFieldsErr` gives the same message, and the checks run in the same order.
  - `completeSaleForReplay` defaults to `pos.CompleteSale`, and `journalNow` defaults to `time.Now`.
  - The allowlist quarantine still ignores an insert failure and answers 200. The `switch_off` subtest asserts this; I watched it pass.
  - Changes that apply regardless of the switch:
    - `TillsRepo.DeleteTill` now runs in a transaction and also deletes `sync_journal_failures` rows. I read it: errors are checked and the rollback is deferred.
    - Migration 162 creates an empty table.
    - Housekeeping gets a description row only.
    - An open `sync.journal_entry_failing` Problem is resolved in memory with the switch OFF.

  None of these changes sync outcomes.

### New findings

#### N1 MEDIUM: version skew can quarantine a paid sale at first sight (ADR wording / enabling condition)

- **Where:** `internal/pos/sales.go`, `netPayments` (tip recipient enum, line ~846), `CompleteSale` (age-verification outcome ~1076, `MaxVoucherIssuesPerSale` in `computeSaleTotals`, ~663). All of these are wrapped as `ErrInvalidSaleInput`. The journal has no contract-version gate on the main till: I grepped `internal/pages/sync*.go` and found none.
- **Scenario:**
  1. An additional till runs a newer build that adds a tip recipient value, an age outcome, or a higher voucher-issue limit.
  2. It sells and is paid.
  3. The older main till's shape validator refuses the entry.
  4. With the switch ON, the main till quarantines the sale at first sight (up to 3 per till per hour, then the strike rule takes the rest).
  5. The sale is missing from the main till's books until a human acts. FS-2b "Try again" would fail the same way until the main till is upgraded.
- **Impact:** nothing is lost (`payload_json` is intact), so this is not data loss. But it is a silent drop from the books caused by the main till, which the ADR's point 1 claims cannot happen ("depends on no main-till setting"). The software version is main-till state.
- **Fix (docs, before enabling):** add version skew to residual risk (1), or add an enabling condition that the main till must run a build at least as new as every additional till. A code fix (journal version gate) would be a separate card.
- **Does not block merging while dark.**

#### N2 LOW: a failed failure-row write on the strike path leaves no Problem

- **Where:** `strikeJournalFailure`. When `RecordJournalFailure` fails, it returns the original error before `WarnProblemf`.
- **Effect:** the batch keeps answering 422 with only a log line. The ADR's "if that failure write fails too, only a log line remains" names this for the insert-failure path. It applies to the strike path in the same way, so it is consistent with the ADR.
- **Action:** none required.

### Not verified

- No full-suite, race, lint or guard runs (disk is 100% full; only targeted tests were run).
- Did not re-run the round 2 Tester mutants (M3e, M9a survivors).
- Did not check whether the ut-docs ADR PR is opened or merged. I only read its branch tip.
- No driven run of the till; this is a backend-only change, dark by default.
- Rest of the diff (repos, migration checksum, i18n keys) only skimmed for high-severity issues; none found.

Pre-flight: round 2 record and the diff of the H1 area read; fixes re-verified by reverting them (red) and restoring (green). Reviewer model: Opus 5.5 (builder: Fable/Sonnet). N1 goes into the ADR-0065 amendment as an enabling condition (ut-docs#8338).
