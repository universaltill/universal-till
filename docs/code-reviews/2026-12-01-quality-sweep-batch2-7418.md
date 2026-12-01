# Review: quality sweep batch 2 (epic ut-docs#7418)

- **Items**: SALE-2 #7593 (migration 137 `sales.tax_inclusive`, no flag),
  SALE-1 #7592 (dark flag `pos.zero_total_completes`), AUTH-2 #7601 (dark
  flag `auth.lockout_sliding_window`). Branch `fix/7418-sweep-batch2` on
  `5e6e2be4a`.
- **Author**: Sonnet 5.5 Dev subagent (BA+Architect design by Opus 5.5).
  **Tester**: Opus 5.5 subagent (tests, mutation run, local gate, driven
  run). **Reviewer**: Opus 5.5, one combined review of the batch (Fable
  unavailable). A different model from the Dev.
- **Pre-flight**: en.json → 1 new key `pos.toast.zero_total_with_tax` with
  its `en.meta.json` entry (English only, ADR-0160; `guard-i18n.sh` and
  `guard-i18n-meta.sh` pass); help topic → n/a (both flags dark; SALE-2
  changes no screen, only the VAT bands of a fully discounted sale; help
  lands with the flag-on cards); docs-shots → surface record refreshed with
  `update-docs-shots-surface-hash.sh` (`init.go`, `eod_method_tax_bands.go`,
  new `zero_total_tender.go`), no rendered page changes,
  `run-docs-shots-guard.sh` passes; LAN-sync journal contract → deferred
  (ut-docs `reference/contracts/pos-lan-sync-journal.md` 1.13.x → 1.14.0,
  optional `sale.tax_inclusive`, "absent = infer; primary first": separate
  ut-docs PR, epic checklist); `reference/` otherwise n/a; README n/a; ADRs
  none contradicted (ADR-0100 append-only migrations: 137 is new and pinned).

## What shipped

| Item | Change |
|---|---|
| SALE-2 | Migration 137 adds `sales.tax_inclusive` (CHECK 0/1, NULL = before the column) and the same column on `sales_archive`. `CompleteSale` stores the mode once; every band/refund/invoice/replay reader uses `pos.SaleTaxInclusive` (stored wins, else the header inference). Legacy inference: a tax-free header whose discount wipes out a positive subtotal reads inclusive. The Z report gives no band to a fully discounted sale with no tax, charge or single-purpose voucher. The journal carries the optional `tax_inclusive`. |
| SALE-1 | Flag on (exactly `"true"`) and main/standalone till only: a 0.00 basket completes with no payment leg (zero legs dropped, positive legs kept, a typed tip refused), and only when `pos.SaleTaxTotal` is 0 — otherwise the basket comes back with `pos.toast.zero_total_with_tax` and nothing is recorded. |
| AUTH-2 | Flag on: failures are counted in a 10-minute sliding window (`failTimes`); a correct PIN no longer clears them or the lock; same 5-failure lock and escalation. Flag off: today's code path. Seam `SetSlidingLockoutCheck` installed by `pages.Init`; auth stays SQL-free. |

## Focus checks

- **Legacy inference + Z zero-band rule, money**: the skip needs
  `tax_total == 0 && subtotal > 0 && discount_total >= subtotal`, no service
  charge, no single-purpose voucher. `computeSaleTotals` apportions the sale
  discount across bands (`VATBandsForSale`) and clamps a negative tax to 0, so
  with `discount >= subtotal` every band's gross is ≤ 0: no positive taxed
  band can exist, the sale took no line revenue, and nothing real is dropped.
  Any sale that recorded tax (`tax_total != 0`) is untouched, and for those
  the stored mode equals the old inference (checked against the identity
  `total == subtotal - discount + sc + vit`). Multi-purpose voucher issues
  are never banded, so their presence does not block the skip.
- **Migration**: append-only (137 new, checksum pinned in
  `shipped_migrations_test.go`); `sales_archive` gets the column and the
  reset column list includes it (new round-trip test below). Mirror adoption
  (`sales_mirror_repo_copy.go`) and the cloud sale detail do not carry it:
  adopted/legacy rows are NULL and fall back to the inference (follow-up
  `mirror_sales.tax_inclusive`, already on the epic). The 094 mirror triggers
  don't list the column, and nothing updates it.
- **Journal replay**: `SaleDetail.TaxInclusive *bool` with `omitempty`
  (absent = nil = inference; a stored false is still sent). No
  `DisallowUnknownFields` on the sales journal, so an older main till
  ignores the key. Replay passes it into `SaleInput.TaxInclusive`, so the
  main till stores the origin's mode. Both shapes tested
  (`TestJournalReplay_ZeroTotalInclusiveSaleApplies`,
  `..._LegacyZeroTotalWithoutFieldApplies`).
- **SALE-1 G1/G2**: G1 — the path is gated on not-a-replica (now fail-closed,
  R1); additional tills keep today's refusal
  (`TestTender_ZeroTotal_FlagOn_AdditionalTillStillRefuses`). G2 —
  `pos.SaleTaxTotal` is the same `computeSaleTotals` `CompleteSale` uses;
  non-zero tax or an error refuses before `completeTender`, nothing written
  (`..._TaxCarryingZeroRefused`). The flag is read only when the total is
  already 0, so the flag-off path is unchanged (`len(payments) == 0 &&
  !zeroTotalPath` ≡ today when the flag is off). `formTipLeg` can be stale
  after legs are dropped, but it is only dereferenced when a tip > 0 passes
  `tip > total` — impossible at total 0.
- **Dark flags**: both read `strings.TrimSpace(v) == "true"`; missing, `"1"`,
  `"TRUE"`, `"on"`, read error are off (table tests, and the Tester's
  mutation run killed case-folding and no-trim variants).
- **AUTH-2 concurrency**: the flag is read before `s.mu` (it may hit the
  DB), then one locked section per begin/end; `beginAttempt` prunes and
  counts `len(failTimes) + inFlight`, so concurrent guesses still cannot
  overshoot the window (`TestSlidingLockout_ConcurrentGuessesHoldWindow`).
  A flag flip between begin and end only changes which counter the outcome
  lands in. **Flag off**: `failLocked(false)` is today's `failures++`; the
  only extra writes (`failTimes = nil`) touch a field nothing reads when
  off; `lockout_test.go` unchanged and green.

## Findings

| # | Severity | Finding | Outcome |
|---|---|---|---|
| R1 | Medium (money, flag-on only) | Method x VAT-rate cross-tab out of step with the new Z skip. `computeEODMethodTaxBandsFromSales` skips only payment-less sales, so a fully discounted sale that still carries a payment (an inclusive 12.00 item discounted 50.00 plus a 20.00 multi-purpose voucher issue paid in cash) skipped TaxBands but booked a -38.00 band (net -31.66, tax -6.34) against cash in the cross-tab. The cross-tab rows then no longer reconcile to TaxBands. | **Fixed** (TDD): shared `pos.SaleHasNoTaxBands`, used by both. `TestEODMethodTaxBands_FullyDiscountedSaleWithPaidVoucherReconciles` (stored nil and true). Red with the skip removed: `cross-tab = [{Method:cash RateBP:2000 Net:-3166 Tax:-634 Gross:-3800}], want none`. |
| R2 | Low (G1 hardening) | `zeroTotalSaleEnabled` used `d.SyncPrimaryURL`, which swallows a settings read error and then reads as "main till", so G1 failed open on a read error. | **Fixed**: `d.Settings.IsReplica(ctx)`; an error refuses the zero-total path. Not unit-tested: no seam makes only that read fail while the flag read succeeds (the Tester's E8b mutation still pins the replica check itself). |
| R3 | Test gap (Tester) | The reset/restore column list for `tax_inclusive` was not covered (Tester mutation E7 survived). | **Fixed**: `TestResetThenRestoreRoundTrip_SaleTaxInclusive` (seeds 0, which a dropped column cannot fake). Red with the column removed from the list. |
| R4 | Test gap (Tester) | The sliding tests used `lockoutWindow` itself, so changing the constant passed them. | **Fixed**: `TestSlidingLockout_WindowIsTenMinutes` with literal 10m-1s (still counted, 5th locks) and 10m+1s (aged out). Red for a 9-minute and an 11-minute window. |
| R5 | Nit | `pages.Init`'s flag closure built a `settings.Store` per PIN check. | **Fixed**: one store, hoisted. |
| R6 | Low | AUTH-2: a flag read error reads as off, so the sliding window can drop to today's behaviour on a DB error. | Accepted: the batch's dark-flag rule (error = off = today), and today's lockout still applies. |
| R7 | Info | AUTH-2 costs two settings PK reads per PIN check (begin + end) so a flip from admin. is live. | Accepted. |
| R8 | Info | Legacy (NULL) rows: a fully discounted tax-free header now reads inclusive on refund/invoice. For such a sale the bands are 0 in either mode at 0 %, and at a positive rate the discount already zeroed the tax; zero-total sales were unreachable from the cashier tender before SALE-1. | Accepted. |
| R9 | Info | Tester's surviving mutants E11 (success resets the counter when sliding), E12/E13a (prune removed from one of the two sites) are equivalent: `failures` is unused when sliding, and the other site still prunes; E12+E13a together were killed. | Accepted. |

Recurring bugs checked: no new file writes (`os.MkdirAll`/`paths.Data` n/a);
SQL only in `internal/data`; amounts stay `money.Money`/minor units; no real
shop names or secrets in tests.

## TDD re-verification (Reviewer, revert → run → restore in the batch worktree)

Log: `temp/fable-sweep-till/review-b2/tdd.log`.

| Mutation | Test | Result |
|---|---|---|
| `tax_inclusive` dropped from the reset column list | `TestResetThenRestoreRoundTrip_SaleTaxInclusive` | FAIL (as expected) |
| `lockoutWindow` 11 min | `TestSlidingLockout_WindowIsTenMinutes/aged_out_at_10m+1s` | FAIL |
| `lockoutWindow` 9 min | `.../still_counted_at_10m-1s` | FAIL |
| Z zero-band rule disabled | `TestEODTaxBands_FullyDiscountedInclusiveIsZero` | FAIL |
| `CompleteSale` does not store the mode | `TestCompleteSale_PersistsTaxInclusive` (both modes) | FAIL |
| cross-tab skip removed | `TestEODMethodTaxBands_FullyDiscountedSaleWithPaidVoucherReconciles` | FAIL |
| `IsReplica` error ignored | `TestTender_ZeroTotal_*` | pass (R2: no seam) |

Plus the Tester's mutation run (`tester-b2/fp.log`): flag value, case,
trim, primary check, G2 check, tip refusal, success-resets, concurrent
window — all killed except the equivalent ones in R9.

## Verification

- `go build ./...` and `go vet` of auth/pos/data/pages/db at **every
  intermediate commit state** (materialised outside the worktree), JSON
  states of `en.json`/`en.meta.json` parse with no duplicate keys at every
  step; final committed tree = working tree.
- `go test ./internal/{auth,pos,data,db,pages,settings,i18nmeta}/...` green
  after the review fixes (log `review-b2/pkgs.log`).
- `guard-i18n.sh`, `guard-i18n-meta.sh`, `run-docs-shots-guard.sh` pass.
- Tester's full suite: only `TestChannelOrderVendoredSchemaIsCurrent` and
  the network-timing `TestPendingClient_F3_...` failed, both also outside
  this diff; the gate steps that failed fail the same on base (wiring tests
  needing CI context) or on the local depth-fetch steps (111, 121), not on
  this change.

## Verdict

**Approve** after R1–R5. Both flags stay dark; SALE-2 ships live (additive
column, Z correctness for fully discounted sales only).

## Deferred (epic checklist)

- ut-docs PR: LAN-sync journal contract 1.14.0 (optional `sale.tax_inclusive`).
- `mirror_sales.tax_inclusive`; main-till capability signal for zero-total on
  additional tills; kiosk zero-total checkout; SaleDiscount cap (with
  SALE-5); invoice VAT table for an over-discounted sale; ADR-0230 entries
  for both flags; help updates when the flags turn on.
