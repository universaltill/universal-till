# Review: the sales journal carries the provider's payment id (ut-docs#8567; ADR-0284, Proposed)

Date: 2026-12-24. Independent review: **pending**.

- `JournalSalePayment` gets `transaction_ref`, filled from `payments.trace_id` (what the plugin's authorize returned). Omitted when empty, so a payment without one encodes as before.
- Only a plain id travels; digits long enough to be a card number stay on the till. The free-text reference, masked number, approval code and terminal id still never travel.
- **Merge only after ut-cloud accepts the field**: the cloud refuses unknown journal fields, so card sales would be refused and retried later.
- Sales the cloud already holds are not sent again for this.
- Overlaps with the open branch `feat/8722-slip-text-cloud-lan` (same struct). Its test lists `TraceID` as kept on the till; that entry moves to "sent".

Red first: `undefined: journalTransactionRef`.
