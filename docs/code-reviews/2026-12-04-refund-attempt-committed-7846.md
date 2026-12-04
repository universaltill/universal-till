# Review — refuse a resubmitted refund attempt that already committed (ut-docs#7846)

- **Date:** 2026-12-04
- **Branch:** `fix/7846-refund-attempt-committed`
- **Author:** Dev subagent (Sonnet); **Reviewer:** independent subagent (Opus), different model.
- **Complexity:** medium (payments, money safety).

## What shipped

`POST /api/refund` used the per-render `refund_attempt_id` only for the in-flight lock (#7045) and the
provider leg key. Nothing recorded that an attempt had committed, so a stale form (Back/bfcache, a
second screen) resubmitted after the first refund could refund again when the remainder still fit.
Cash refunds had no leg row at all.

- Migration `142_refund_attempts.sql`: table `refund_attempts`
  (`original_sale_id`, `refund_attempt_id`, `return_sale_id`, `created_at`), PK on the first two.
  Till-local, so it's listed in `nonAdminTables` in `sync_admin_repo.go`. The checksum is pinned.
- `internal/data/pos_repo.go`: `InsertRefundAttemptTx` maps a UNIQUE clash to
  `ErrRefundAttemptCommitted` (it does not use "on conflict do nothing"), plus `RefundAttemptCommitted`.
- `pos.SaleInput.RefundAttemptID`: `CompleteSale` writes the row inside the return's transaction,
  next to `InsertSaleLink`.
- `internal/pages/refund_page.go`: a pre-check under the per-sale lock, before the guard state,
  leg journal, provider call and fiscal sign.ask. A committed attempt gets 409
  `refund.error.already_refunded` and header `X-UT-Refund-Refresh: already_refunded`. A lookup error
  gets 500 (fails closed). The backstop `ErrRefundAttemptCommitted` from `CompleteSale` maps to the
  same 409 only when no money moved. A card refund already sent falls to `refunded_not_recorded`,
  which is visible, never silent.
- `web/ui/pages/refund.html`: only that 409 reloads, via `location.replace(…?notice=already_refunded)`.
  GET renders an exact-match whitelisted notice (a `pos-notice`, `role="status"`, ⓘ) at the top of
  the card and scrolls it into view. `history.replaceState` strips the query. No modal.
- i18n: `refund.error.already_refunded` (English + meta, `review: standard`).
- Help: `web/help/en/sell.md`. Docs: `docs/data-model.md`. Contract: ut-docs
  `reference/payment-provider-contract.md` (one sentence, ut-docs PR).
- A form with no attempt id is unchanged.

## Phases

BA → Architect (Opus brief) → UX (copy shortened to two sentences; notice moved to the top of the
card) → Dev (TDD) → Tester → Review → fix round.

## Findings (Opus review: "ship")

No high or medium findings. All four lows were fixed in the fix round:

1. **Low**, backstop 409 branch (`refund_page.go`): it runs after the fiscal sign and had no
   handler test. **Fixed:** the comment now names the fiscal side effect and why it is unreachable
   within one till process (per-sale lock). New `TestRefund_BackstopAttemptCommittedAfterPreCheck`
   inserts the row from `refundBeforeFiscalSignHook`. It expects 409 for cash and
   `refunded_not_recorded` for demopay, with no return recorded.
2. **Low**, `TestRefund_NoOrInvalidAttemptID_Unchanged` never resubmitted an id-less form.
   **Fixed:** `{"", "", long, long}` on a four-unit sale.
3. **Low**, `TestRefund_CashResubmitCommittedAttempt_409` discarded its Scan errors. **Fixed:**
   it now fails on them. This exposed a wrong column name (`qty`, should be `quantity`) in two
   queries that had never run; both are corrected.
4. **Low**, `ReplayRefusedBeforePIN`: **fixed**. It now asserts 409 `already_refunded` before
   the PIN while the row exists, then deletes the row and checks the token as before.

Adapted existing tests: `TestPostRefund_TwoCommittedRefundsOnSameAttemptGetDifferentIdempotencyKeys`,
`TestRefundBind7134_ReturnedStateChangedRefused` and `TestRefundBind7134_ReplayRefusedBeforePIN`
reused an attempt id after a commit, which is now refused by design. The reviewer confirmed each
still protects what it did before (a different id, or the dedupe row deleted).

## Verification

- Red→green, re-checked by the orchestrator: with the handler change stashed,
  `TestRefund_CashResubmitCommittedAttempt_409` fails ("resubmit = 200, want 409 already_refunded");
  with it restored, it passes.
- Tester: `go build ./...` and `gofmt -l .` are clean. golangci-lint on pages/pos/data/db gives
  0 issues. Tests for pages (`Refund|AttemptCommitted`), pos, data and db pass, and `-race` passes
  on the new tests.
- Driven run (real till via `e2e/run-till.sh` + Playwright, emulated touch, 7-line cash sale):
  - A partial refund in tab 1 returns 200.
  - Replaying tab 1's attempt id from tab 2 gives a 409 with the header, then a reload. The ⓘ
    notice is fully in view at 1024×600 and 360px, with no horizontal scroll and no dialog.
  - The line shows "fully refunded", a new attempt id is issued, and a further refund returns 200.
  - A fresh id with nothing left gives a 409 without the header, so no reload.
  - Not driven: German/RTL render, real bfcache Back, offline.

Pre-flight: help topic `updated` (sell.md); docs-shots `regenerated` (`make docs-shots`, which also
covers the stale surfaces from #2901 that turned main red); `reference/` `updated`
(ut-docs payment-provider-contract.md); README `n/a`; en.json key `added` + meta; migration
checksum `pinned`; review record `added` (this file).
