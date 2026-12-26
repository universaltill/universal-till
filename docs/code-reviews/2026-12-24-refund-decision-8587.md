# A manager decides about an unconfirmed refund (ut-docs#8587, ADR-0136 D9.8)

**Why.** "Mark as handled" closed the refund and freed the sale. If the money had gone back, the return was never recorded, and the sale could be refunded twice.

**Change**
- A refund the provider did not confirm, also one found after a restart, shows Refunded and Not refunded instead of Mark as handled. PIN as before.
- Refunded repeats the kept form against `POST /api/refund` inside the till, marked in the request context (never from a request). The provider is not called. Signature, stock, receipt, audit and credit note run as for every refund. The leg becomes `settled/manager_refunded` in the return's own transaction.
- The event id is computed again and must equal the open refund's id. If the sale has changed since, nothing is booked and Mark as handled is offered.
- Not refunded: `resolved/manager_not_refunded`, the sale is free.
- The next refund call carries `closed_refunds`, added after the id is computed.

**Risks to check**
- A wrong "Not refunded" lets the customer be paid twice. The PIN dialog says so.
- The booking skips the permission prompt, because the manager's PIN was checked at the list with the same `refund` permission. Only `bookConfirmedRefund` can set the marker.
- A fiscal device's refund (`okc`) and a refund whose form was not kept have no choice, only Mark as handled: the till has no device receipt, or does not know the lines.
- Refunded with no money at the provider books a return that did not happen. This is the manager's word, and is in the audit.
- If recording fails, the refund stays listed as it was.

**Tests** `refund_decision_test.go`, red first: `decide = 400, returns = 0`; `decision "" = 200, want refused`. Not run: a browser test of the new buttons, a real signing device.

Independent review: pending.
