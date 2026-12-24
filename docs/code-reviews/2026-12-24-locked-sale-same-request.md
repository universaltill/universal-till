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
