# Review: close a settled tap leg at settle time (ut-docs#7390)

Pre-flight: review record added (here); `docs/data-model.md` updated for the live close; no `en.json` key, template, migration or help-topic prose changed (no user-visible change: before this, boot closed such a leg as `attempt_settled` and never listed it); `web/help/img/manifest.json` surface hash refreshed (commit needs `Docs-Shots-Unchanged: true`); ADR-0136 amendment (Decision 9.2/9.5/9.6) is in ut-docs; no follow-up card needed.

- Card: universaltill/ut-docs#7390 (payments, money/data-integrity risk high).
- Author: Sonnet 5.5 (Dev subagent). Review: Opus 5.5, an independent subagent and a different model from the author. A Tester subagent ran in parallel.
- Branch: `fix/7390-settle-time-tap-leg-close`.

## What shipped

When a live check or settle decides a tap/phone attempt, its journal leg is now closed at once instead of waiting for the next boot. This covers the register's pending-tap check (not paid), a manager's "not charged" on the locked leg (with the broker or as an override), and the attention resolve (`not_charged` / `charged_refund_at_provider`). The close appends `resolved` with reason `attempt_settled_live` to an `unknown`/`asked` leg. No `warned` row is written and nothing is sent to the provider or the broker.

- `internal/data/payment_leg_journal_repo.go`:
  - New move: `unknown|asked -> resolved`. `appendTx` pins it to reason `attempt_settled_live` on a key that is not `refund:`, and refuses that reason on every other move.
  - `CloseSettledTapLeg` reads the latest row and appends in one transaction. It does nothing for any state other than unknown/asked.
- `internal/pages/payment_leg_journal.go`: `closeSettledTapLeg` re-reads the attempt and applies `attemptDecided`, the boot predicate. It skips a key that a kiosk or table-QR basket holds locked (`unattendedLockedLeg`, using the new `SessionBasketManager.HoldsLockedLeg`). It is best effort and logs any failure.
- Call sites: `tapUnlock`, which covers the check and both resolve modes, and the unknown/asked case of the attention resolve. All of them run under `tapLegInFlight(key)`.

## Findings

| # | Severity | Finding | Outcome |
|---|---|---|---|
| R1 | Minor | The table-QR half of the locked-key exclusion (`d.SelfOrderSessions.HoldsLockedLeg`) was not exercised in `pages`. A mutant that drops it passed every `_7390` test. Only the kiosk half and the unit `HoldsLockedLeg` test existed. | **Fixed.** Added `TestTapAttentionResolve_TableQRLockedLegNotClosed_7390`. It passes on the fix and fails on the mutant (`"leg_resolved":true`). |
| R2 | Low | The kiosk lock is set (`LockTender`, `pos_api.go`) a few statements after the `unknown` journal row is written, and the authorize path does not take `tapLegInFlight`. In theory, an attention resolve that lands in that window could close a leg the kiosk is about to lock. | Accepted. The attention resolve only acts on an attempt that `NeedsAttention` (aged), and a fresh tender's attempt is not aged. A retry of the same tender keeps its lock across the re-ask (`LockTender` merges). If it ever happened, the kiosk's re-ask would fail closed (`resolved -> asked` is refused), and no money moves. |
| R3 | Nit | On the first run of the pages subset, while the Tester was restoring files in the shared tree, one run failed. It did not reproduce in 3 full-subset runs and a `-count=5` run of `7390\|7039`. | Accepted. Attributed to the concurrent tree mutation. |

Checked and found correct:

- **Transition guard.** Only `unknown|asked -> resolved` is allowed, and only with `attempt_settled_live`. `""`, `manager_resolved` and `attempt_settled` are refused on it. The live reason is refused on warned->resolved and unknown->warned. A refund key is refused in `appendTx` (a mutant that drops this check is caught) and earlier, in `closeSettledTapLeg`.
- **Ordering.** The close follows the attempt write and re-reads the attempt. A failed or undecided re-read does not close. An approve does not close, because `approved` without `charged_no_sale` fails `attemptDecided`. Every call is under the held guard, which the hook test proves for the check, resolve and attention paths.
- **No double close.** The read and append share one transaction. A second call returns `closed=false`. A stale boot pass after the live close appends nothing, on both the `AppendChain` and the `warnLeg` paths.
- **Error handling.** The journal error is logged only. The settle answer, audit, reversal of earlier captured legs and the unlock are unchanged, and boot's `attempt_settled` fallback still closes the leg (AC16).
- **Engines.** The cashier's own lock on E4 is refused earlier, in `settleAttentionAttempt` (`staffLockedKeys`). On E1–E3 the cashier engine rotates its attempt id, so the key is never re-asked. Detached guest-order baskets never tender.
- **CLAUDE.md rules.** Raw SQL is only in `internal/data`; test-only SQL in `_test.go` follows existing precedent. No money conversion, i18n, modal or migration is involved.

## Verification (reviewer, personal)

- I re-verified TDD in a throwaway `git worktree` (removed afterwards), not the shared checkout:
  - With the `tapUnlock` close call removed and the locked-key exclusion stubbed, E1/E2/E3/asked-leg/hook/kiosk tests fail with the claimed messages (`want resolved/attempt_settled_live`, `hook calls = 0`, `"leg_resolved":true`).
  - With the refund-prefix check dropped from `appendTx`, `TestLegJournal_LiveCloseRefusedOnRefundKey_7390` fails.
  - With the table-QR half dropped, the new R1 test fails.
- `gofmt -l` (data, pages, pos) is clean. `go vet ./internal/data ./internal/pages ./internal/pos` is clean.
- Passing runs:
  - `go test -count=1 ./internal/data`
  - `-run HoldsLockedLeg ./internal/pos`
  - `-run '7390|7039|7027|7025|7391|7028|TapAttention|LegReconcile|TapCheck|TapResolve|Leg' ./internal/pages`

## Verdict

Approve, with R1 fixed. No deferred items.
