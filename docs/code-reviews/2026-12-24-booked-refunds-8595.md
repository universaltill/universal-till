# A refund call says what is already booked (ut-docs#8595)

**Why.** A plugin could not tell a refund the till never booked from a second refund of the same amount, and guessed by time and amount.

**Change.** `original_payments[].refunded_amount` (minor units) on `payment.<key>.refund`. Contract: ut-docs PR 8775.

**When it is sent**: nothing refunded yet on this method (0), only one payment of the method (all its refunds), or every refund stored per payment. Otherwise left out.

**Risks to check**
- It is what THIS till has booked. A joined till that has not synced can say too little, so a higher provider total is no proof that this refund was already made. The contract
  forbids a plugin to answer "approved" on that alone.
- It must not change the event id, or an open refund could be sent again under a new id. It is added after the id is computed; tested.

**Tests** `refund_booked_amount_test.go`, red first: `refunded_amount = <nil>, want 0`.

Independent review: pending.
