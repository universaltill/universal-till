# Review: quality sweep batch 1 (epic ut-docs#7418)

- **Items**: PAY-1 #7589, PAY-2 #7590, PAY-3 #7591, PAY-4 (epic checklist),
  SALE-3 #7594, SALE-4 #7595, FS-4 #7599, AUTH-1 #7600, PERF-1 #7602.
  Branch `fix/7418-sweep-batch1` on `acf0f2b9e`.
- **Author**: Sonnet 5.5 Dev subagent (BA+Architect design by Opus 5.5).
  **Tester**: Opus 5.5 subagent (PASS all 9, full local gate, driven run with
  both flags on). **Reviewer**: Opus 5.5, one combined review of the batch
  (Fable unavailable). A different model from the Dev.
- **Pre-flight**: en.json → 4 new keys, each with an `en.meta.json` entry
  (English only, ADR-0160); help topic → n/a for PAY-1/PAY-2 (dark flags,
  help lands with the flag-on card); `web/help/en/sell.md` already says "a
  payment can't be refunded more than it has left", now true for one payment
  too (PAY-3); the PIN-change cap (AUTH-1) is shown by its own message,
  help line deferred → epic checklist (a topic edit means a `make docs-shots`
  run); docs-shots → surface record refreshed with
  `update-docs-shots-surface-hash.sh` (shop_flags.go new, users_page.go), no
  rendered page changes, `run-docs-shots-guard.sh` passes; `reference/` →
  n/a; README → n/a; ADRs → none contradicted.

## What shipped

| Item | Change |
|---|---|
| PAY-1 | Dark flag `kiosk.require_payment_plugin` (exact `"true"`): the kiosk offers and accepts only methods whose payment plugin declares `payment.<key>.authorize`, never a voucher; lookup error → no method. |
| PAY-2 | Dark flag `payments.refuse_noncash_overtender`: `completeTender` refuses a non-cash leg charged above what is still due, before any reader/authorize. Not in `CompleteSale`/replay. |
| PAY-3 | A single traced leg is netted like several; a refund above its remaining → 409 `refund.error.payment_exhausted` before approval, fiscal or provider. |
| PAY-4 | A JSON payment leg in a currency other than the shop's → 400; empty/same → stored as the shop currency. |
| SALE-3 | Negative sale discount → 400 at tender and `ErrNegativeSaleDiscount` in `CheckPaymentCoverage`; `computeSaleTotals` untouched (replay pinned). |
| SALE-4 | Close = load + expected cash + compare-and-set update in one `BEGIN IMMEDIATE` tx (all reads via tx); adjustments check + insert in one tx; `ErrShiftNotOpen` → 409. |
| FS-4 | No-sale and cleared-basket push cursors trail `salesPushSettle` like the sales cursor. |
| AUTH-1 | "Taken" counts as a failed attempt; cap of 5 PIN changes (or taken refusals) per user per rolling 24 h on `/api/pin/change` and the users page (keyed on target), checked before any lookup, fail closed; taken refusals audited. |
| PERF-1 | Held order numbers for the 99-number block read in 2 grouped queries instead of 2 per candidate. |

## Focus checks

- **Dark flags**: both flags read through `shopFlagOn` (after the R2 fix) —
  only `TrimSpace(v) == "true"`; missing, `"1"`, `"TRUE"`, `"on"`, read error
  and nil Settings are off (`TestKioskCheckout_FlagOff_Unchanged`,
  `TestTender_FlagOff_CardLegAboveDueAcceptedAsToday`).
- **PAY-2 not in CompleteSale/replay**: the only caller is `completeTender`
  after `CheckPaymentCoverage`; `netPayments`/`CompleteSale` unchanged.
- **SALE-3 not in computeSaleTotals**: confirmed;
  `TestJournalReplay_NegativeDiscountSaleStillApplies` pins replay.
- **SALE-4 transactions**: no `r.db` read inside the close tx (shift row,
  cash payments, cash tips, adjustments all via `r.exec(tx)`); no nested
  `WithTx`; `ShiftOpenExists(tx)` + insert in one tx. The DSN's
  `_txlock=immediate` serialises closers; the loser sees `closed_at` set and
  gets `ErrShiftNotOpen`. Only `pos.CloseShift` calls `LoadShiftForClose` /
  `UpdateShiftClose`.
- **AUTH-1**: the cap runs before `ChangeOwnPINVia`/`FindUserByPIN`, so a
  capped request learns nothing; a count read error refuses; taken rows are
  audited and counted. No new oracle: the cap message does not depend on the
  PIN. `audit_log` has an `(entity, action, created)` index.
- **PERF-1**: IN lists are built only from `strconv.FormatInt` of the lane's
  integer bounds and the constant `"C-"` prefix — no request text; block
  size is bounded by `orderNoLane` (99). Equivalence table test against a
  copy of the old per-number lookup.
- **FS-4**: rows are ordered `(created_at, id)`; the cursor moves to the last
  settled row or not at all; one batch per tick, so an unsettled page cannot
  spin; receivers are `ON CONFLICT(id) DO NOTHING`.

## Findings

| # | Severity | Finding | Outcome |
|---|---|---|---|
| R1 | **High (money, flag-on only)** | PAY-2 `CheckNonCashOvertender` subtracted `ChangeGiven` from every non-cash leg, but only the fiscal device (`okc`) nets change out of its authorize; a card reader is asked for the gross `Amount` (`pos_api.go` authorize loop). `{"method":"demopay","amount":5000,"change":4880}` on a 1.20 basket passed the check and the reader was asked for 50.00 — the exact over-charge the flag exists to stop. | **Fixed** (TDD): the charged amount is `Amount - TipAmount`, less `ChangeGiven` only for methods in `changeNetted` (`fiscal.MethodKeyOKC`); legs before still count at their net. New cases `card 5000 change 4880`, `cash 100 + card 50 change 30` (unit) and the change-carrying leg in `TestTender_FlagOn_CardLegAboveDueRefusedBeforeAuthorize` (0 authorize calls). Red before the fix: unit "want overtender=true, got err=<nil>"; pages "authorize calls = 1, want 0". |
| R2 | Nit | `kioskAuthorizedMethods` read its flag itself instead of `shopFlagOn` (Tester note). Its flag-on test only `t.Logf`'d when the "no methods" message was missing (and looked for the wrong text). | **Fixed**: uses `shopFlagOn`; the test now asserts "No payment methods are available". |
| R3 | Low | `TestDisplayNoHeldBlock_TwoQueries` counts the helper's queries only; it cannot see how `NextDisplayNo` uses it (the repo has no injectable executor). The allocator calls the helper once, before the loop (read); allocator behaviour stays covered by the existing `NextDisplayNo` tests (green). | Accepted. |
| R4 | Low | SALE-4 race tests are probabilistic (Tester note); the deterministic guard is `TestUpdateShiftClose_SecondCloseAffectsNothing`. Reverted, the race test failed on this run ("2 closes succeeded, want exactly 1"). | Accepted. |
| R5 | Low | AUTH-1 residuals: the cap is per till (follower tills count their own audit rows); a manager with `user_management` gets 5 probes per target per day, and could create users to get more — but that role can already set any PIN. | Accepted, documented in the design; no new card. |
| R6 | Info | PAY-3: the GET refund screen now does the two netting reads for a single-leg method too (picker still only for 2+ legs). Negligible. | Accepted. |
| R7 | Info | SALE-4: closing a non-existent shift now answers 409 instead of 500 (same message). Better. | Accepted. |

Recurring bugs checked: no new file writes (`os.MkdirAll`/`paths.Data` n/a);
no SQL outside `internal/data`; amounts are `money.Money`; no real shop names
or secrets in tests.

## TDD re-verification (Reviewer, own worktree)

Each fix reverted (or neutralised) in a separate worktree, the item's test
run (red with the claimed error), the fix restored (green):

| Item | Red on revert | Green |
|---|---|---|
| PAY-1 | picker must not list "card" with no authorize hook | yes |
| PAY-2 | pages: authorize calls = 1, want 0; unit: card 5000 on 120 not refused | yes |
| PAY-3 | full refund to card: want 409 payment_exhausted, got 200 | yes |
| PAY-4 | want 400 invalid payment currency, got 200 (leg stored EUR) | yes |
| SALE-3 | pages want 400 got 200; unit want ErrNegativeSaleDiscount got nil | yes |
| SALE-4 | second close err = nil; 2 closes succeeded; adjustment race failed | yes |
| FS-4 | cursor moved inside the settle window (both journals) | yes |
| AUTH-1 | pin_change_taken audit rows = 0; after 5 taken answers err = nil, want ErrLockedOut | yes |
| PERF-1 | equivalence: block lookup counted a collected order as held (predicate dropped) | yes |
| R1 | see Findings | yes |

## Extra verification

- Every per-item commit state built with `go build ./...`, `go vet` on
  pages/pos/data/auth and `gofmt -l` clean (materialised in a scratch
  worktree before committing).
- Final tree after the review fixes: `go test -count=1` of
  `./internal/pos`, `./internal/data`, `./internal/auth` and the full
  `./internal/pages` package all ok (pages 605 s). The Tester's full gate
  (build, vet, golangci-lint, guards, all packages) ran on the pre-review
  tree; only pre-existing base failures there.
- `bash scripts/ci/run-docs-shots-guard.sh` passes after the surface refresh.

## Verdict

**Approve** after R1 and R2 fixes. Both flags stay dark.

## Deferred (epic ut-docs#7418 checklist)

- ADR-0230 till-slice catalogue entries for both flags.
- Kiosk fallback to pay-at-counter when no method can be authorized (owner).
- `self-order.md` help when PAY-1 turns on; a `users.md` line for the
  PIN-change cap (needs a docs-shots run).
