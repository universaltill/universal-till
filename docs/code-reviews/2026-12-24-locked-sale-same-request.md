# Review record: a locked sale is retried only with its own requests (review 2026-12-24)

## What changed
- `completeTender`: the authorize payload and request id of a leg are built by one closure, `legRequest`.
- A sale locked on an unknown payment is checked before any plugin is asked:
  - every leg that has a pending request (captured or unknown) must produce that same request id;
  - otherwise it is refused unasked (`paymentOutcomeUnknownError.RequestChanged`, toast `pos.toast.payment_locked_same_request`) and
    stays locked.
  - The case that matters is a typed reference. The tender signature ignores the reference, but the request id includes it.
- A refusal on a retry no longer frees a locked sale while one of its unknown legs was not asked again in that try. The sale stays
  locked, nothing is returned, the cashier sees "may have been charged", and a Problem names the leg.
- Help (payments), CHANGELOG, en text and meta.
- Tests:
  - New: `TestTender_LockedSaleRefusesAChangedReference` (with an approval and with a decline for the new id) and
    `TestTender_LockedSplitStaysLockedWhileALegIsUnknown`.
  - Changed, because they encoded the old behaviour: `TestTender_LockedRetryDeclineReversesEarlierAttemptLegs` now expects the lock to
    stay. `TestTender_RetryWithChangedReferenceIsRefused` replaces the superseded-capture test.
    `TestTender_ClientDisconnectOnRetryStillSettles` retries with the same reference.

## Risks (payments)
- A cashier who typed a reference by mistake on the first try cannot change it while the payment is unclear. Pay again with the
  same reference, or New sale; New sale hands the unknown leg to a manager.
- The kiosk (self_order_shop.go) shows its general unknown-outcome text for the refusal. Kiosk files were left alone; another agent
  works there.
- The superseded-capture reversal after a full approval stays in place as a safety net. A locked retry can no longer reach it.

## Tests
- Red:
  - `the changed request reached the plugin: 2 calls [...:0:f9f30a20af13cfe1 ...:0:f2c777b7ae995f90]`
  - `the sale was freed with leg 2 still unknown`
- Green: `go test ./internal/pages -run 'TestTender_|Tap|TestFiscalSignAsk|Abandon|Locked|Retry|CardReader|Kiosk|SelfOrder'`.
- Guards: i18n, data-access, core-neutral, docs-shots, help-drift.
- Not run: the full pages suite, lint, browser tests.

Not in this PR: item 3 (a pages test for the `settled` check in HadUnconfirmedRefund), because that code is on #3128 and not on main.
Item 5 (the manager step) comes later.

Independent review: pending.

## Follow-up 2026-12-25 (train review, M1): a retry that could not ask a leg
- **Fault.** A locked sale was paid again and the payment journal could not be written. The journal branch of `completeTender` freed
  the sale: lock gone, captured legs refunded, new request ids. The unknown leg could then be charged a second time. With one card the
  cashier read "Nothing was charged" while the first charge was still unknown.
- **Fix.** `stayLocked` in `completeTender` keeps the lock, the request ids and the captured legs, returns nothing, and answers
  `paymentOutcomeUnknownError`. The decline branch, which had this rule already, uses it too.
  - Journal branch: always on a locked sale, because the leg that was not asked may be the unknown one itself.
  - Tap not started, tap cancelled, refused: only when another unknown leg was not asked again. The answer for the leg itself is
    settled, so a sale whose only unknown payment it was is freed as before.
- **Tap branches: same fault, hard to reach.** The tap must stand before the unknown leg, so it was confirmed in an earlier try, and a
  confirmed tap is not asked again. The tests change its stored attempt row to get there (stamped "charged, no sale", or deleted). No
  normal way to that state was found while the sale is locked. Fixed all the same: the rule is one line.
- **First try with a failing journal: unchanged.** Nothing is unknown, the earlier leg is returned, the sale is free.
- **A journal that stays broken** keeps the sale locked. The way out is the one the toast names: a manager, then New sale.
- **Red before the fix** (`locked_sale_not_asked_test.go`): sale freed in all five locked cases; in both splits also leg 0 refunded and
  `4 different request ids for 2 payments`. The first-try test and the test of a tap confirmed as not paid passed before and after.
- **Seen, not changed:** when a fiscal device approves without a receipt (`fiscalDeviceNoReceiptError`), an earlier captured leg of the
  same try is reversed and the lock is dropped with it. On a retry of [card, device, card unknown] that would free the sale with the
  last card unknown. Found by reading; no test.

Independent review of the follow-up: pending.
