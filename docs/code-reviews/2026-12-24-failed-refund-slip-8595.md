# Paper for a refused card refund (ut-docs#8595)

**Why.** A card provider's certification asks for a receipt when a refund fails. The till recorded nothing for a refused refund, so nothing printed.

**Change.** A refund refusal may carry `receipt_text` (contract: ut-docs PR 8775). `refund_failed_slip.go` prints it once, under "REFUND NOT MADE" and "No money was sent
back. This is not a receipt."

**Risks to check**
- A false "not made" on paper. It prints only for a definite refusal of a first ask (the rule of PR 3128). Unknown, partial and repeated refunds print nothing.
- The provider's text can hold personal data (masked card number). It is printed, not stored, and not logged.
- It follows the printer and the "no customer documents" rule, not the "print receipts automatically" setting, because nothing else offers this paper. No reprint.
- No runtime switch: only a plugin that sends the text can cause it, and no released plugin does.

**Tests**: `refund_failed_slip_test.go`, red first: `printed 0 jobs, want 1`. Fake printer only.

**Merged with main after v0.46.0 (2026-12-26).** PR 3128 is in main and dropped out of the diff. One change: the slip now prints after the check for an
earlier unconfirmed refund of the same sale. Before, the till printed "No money was sent back" while its own screen warned that an earlier refund may
have gone through. Red first: `printed ["... REFUND NOT MADE ... No money was sent back ..."] after an unconfirmed earlier refund, want nothing`
(`TestRefund_RefusedAfterAnUnconfirmedRefundPrintsNothing`). All `TestRefund_` tests pass. Fake printer and fake plugin only.

Independent review: pending.
