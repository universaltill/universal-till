# 2026-12-02 — FS-2a: widened LAN-sync journal quarantine and strike rule, shipped dark (ut-docs#7597)

Pre-flight: ADR-0065 amendment 2026-12-02 and contract row 1.15.1 (ut-docs, same card); migration 162; four `en.json` keys with `en.meta.json` metadata (English only, other languages via Weblate); no `web/help/` change while the switch is dark (revisit with FS-2b or when the owner enables it); README unchanged; no ut-cloud change (no mirrored struct touched, the switch is not a typed-registry key).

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
