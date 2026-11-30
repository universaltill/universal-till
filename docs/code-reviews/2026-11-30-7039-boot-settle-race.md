# Review: boot reconcile vs a live tap check or settle (ut-docs#7039, AC item 1)

Date: 2026-11-30. Lane `lane:cloud-41` (routine `:41`). First built by Sonnet 5.5 on 2026-11-28 (BA, Architect (Opus), Dev, Tester). This cycle: the Sonnet Dev wrote the probe test and both fix rounds. Two independent Opus 5.5 review rounds (a different model from the author); round 2 was scoped to the round-1 fix because round 1 found a money-risk issue. The orchestrator re-verified the TDD claims.

Pre-flight: till behaviour is internal (boot bookkeeping, nothing rendered): help topic n/a, docs-shots surface hash updated (`Docs-Shots-Unchanged`); `docs/data-model.md` updated; ADR-0136 gains a "Clarified by ut-docs#7039" header line and one sentence in Decision 9.5 (ut-docs PR, same card; engineering clarification, no new move); no `en.json` key; README n/a. Supersession check: since the branch point, `main` touched only `web/help/img/manifest.json` in these paths (docs-shots refreshes), the branch merges cleanly, and ut-docs#7039 is open. Items 2 and 3 of the card are already their own cards (ut-docs#7390, #7391).

## What shipped

- `ReconcilePaymentLegs` (`internal/pages/leg_reconcile.go`) runs in a boot goroutine while HTTP serves. Each `asked`/`unknown`/`reversing` leg is now decided under `tapLegInFlight` (`reconcileGuarded`), from the attempt read to the journal append. Each captured non-refund leg is decided under it too (`reconcileCaptured`). A key that a live check or settle holds right now is skipped untouched, and the next process start decides.
- The captured-leg guard is released (release-once, `sync.Once`) **before** `reversePaymentLegs`, so the guard never spans a provider call. The deferred release never frees a key that someone else acquired during that call.
- A captured tap leg whose attempt a manager already recorded as charged, no sale (`approved`/`charged_no_sale`) is closed with `warned/tap_charged_no_sale` then `resolved/attempt_settled` (one transaction), instead of being listed again and inviting a second refund at the provider. Every other captured tap leg is listed as before (ADR-0136 9.5: captured means core confirmed the charge).
- `warnLeg` no longer counts a leg as warned, or logs "refund it there", when its append was refused as a stale transition.
- Test seam `reconcileDecisionHook` (nil in production).
- Tests (`internal/pages/leg_attention_test.go`, all `_7039`): busy key skips the leg (unknown/asked/reversing and captured tap); a skipped leg is closed at the next boot after the settle; boot during a live settle lists nothing; the key is released on every path; the key is held mid-decision (unknown, asked, reversing, captured tap); only `charged_no_sale` closes a captured tap leg (`resolved_not_charged`/`cancelled`/`declined` stay listed); the guard is free during the provider reversal and is never released twice; a stale `warnLeg` is not counted.

## Findings

| # | Sev | Finding | Outcome |
|---|---|---|---|
| T-gap | Medium (Tester, 2026-11-28) | A mutation that released the key right after acquiring it passed every test. | **Fixed:** `TestLegReconcile_KeyHeldDuringDecision_7039` (fails on the mutation in all 3 subtests). |
| R1-1 | Medium (money) | Captured tap legs were unguarded: a manager settle could race boot's `warnChargedTap`, listing a settled tap forever, with risk of a double refund. | **Fixed:** captured non-refund legs are guarded; the guard is released before the provider call. |
| R1-2 | Low | A skipped leg is revisited only at the next process start. | **Accepted:** by design (same deferral as ADR-0136 9.5); doc says so. |
| R1-3/4 | Nit | `data-model.md` overstated the guard; the hook comment did not fit the reversing path. | **Fixed.** |
| R1-5 | Nit (pre-existing) | `warnLeg` counted and warned on a swallowed transition error. | **Fixed** + test. |
| R2-A | Medium (money, ADR) | The round-1 fix closed a captured tap leg on any decided attempt, which would hide a confirmed charge if the attempt said not charged (latent: no current writer produces that). | **Fixed:** only `approved`/`charged_no_sale` closes; ADR-0136 clarified. |
| R2-B | Low | No test caught losing the release-once (double release). | **Fixed:** `TestLegReconcile_CapturedNonTapNoDoubleRelease_7039`. |
| R2-C | Nit | A failed close fell back to listing an already-recorded tap. | **Fixed:** leaves it captured; the next start retries. |

Reviewer observation (no change): under today's invariants the captured race is hard to reach (`settleAttentionAttempt` refuses an `approved` attempt); the guard is cheap defence in depth.

## Verification

- Orchestrator re-verification: forcing the captured close predicate back to `attemptDecided` fails `resolved_not_charged`, `cancelled` and `declined`; restored, all `_7039` tests pass. The round-1 reviewer independently removed the `reconcileGuarded` acquire (4 of 5 `_7039` groups fail) and the `defer` (the probe fails); the round-2 reviewer removed the captured acquire, the pre-reverse release, the decided close and the `sync.Once` (each caught; the last one led to R2-B).
- `go test ./internal/pages -run 'LegReconcile|LegAttention|LegJournal|TapAttention' -race` ok (61 s); `go test ./internal/data -run Leg` ok; `go build ./...`; `gofmt`; `go vet`; `golangci-lint ./internal/pages/...` 0 issues; guards: docs-shots, data-access, fixed-dates, i18n, wip-commits, help-topics ok. The full `internal/pages` suite (over 10 min on this box) and `go test ./...` are left to CI.
- No UI surface changed, so there was no driven run.

Verdict: **approve** after the round-2 fixes.
