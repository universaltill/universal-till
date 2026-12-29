# Clear message when a card refund is refused (ut-docs#9007)

For till 0.48.0. A card terminal can refuse to pay a card back. The till said "declined this refund — try again or
choose another method". Now it says that no money went back with this try, that a manager checks slip and journal, and
that only then the refund is paid once in cash.

**Changed**
- `refundDeclineKey`: `refund_denied` from a plugin that was really asked gets its own text,
  `refund.error.refused_check_then_cash`. State and money handling are as before: the leg is declined, nothing is
  recorded or signed, cash on the same screen is one return.
- The new text is also in the two lists that `provider_declined` was in: the check for an earlier refund that is not
  confirmed (then the till still warns before cash), and the printed "refund not made" slip.
- `refund.error.outcome_unknown` and `refund.error.partial` now also say "Do not give cash".
- Help page "sell", English and German.

**Not changed**
- `declined`, `card_declined`, a busy or unreachable terminal, a missing setup: still `provider_declined`.
- A repeat of a refund that is not clear stays not clear, also when the repeat is refused.

**Plugins.** Nothing new is needed. ZVT already sends `refund_denied` when the terminal declines, aborts or is locked.
Which answer the CCV A960 gives for a girocard is not tried yet (row 12 of the first-day sheet).

**Tests.** Red first on the unchanged till: refused then cash, and refused after a refused cancellation, both got the old
text. New: `TestRefundRefused_*`. All tests with "Refund" in the name pass in `internal/pages`; no full suite was run.

**Second read of the texts.** The first version could be read as "pay cash now". It now starts with "Give no cash yet",
says that an empty journal proves nothing, and that cash is given only after the till has recorded the return. The text
test asked for these points first and failed.

**Disputed payments.** Stripe also sends `refund_denied` when the customer has disputed the payment. Cash would then pay
twice, so the text and the help also ask for that (reviewer's point).

**Old Stripe plugins.** Before 1.14.1 the Stripe plugin sent `refund_denied` for a Tap to Pay refund whose answer was lost.
On such a till "No money went back" can be false, and only the manager's check of the provider's list prevents a double
payment. Shops should run Stripe 1.14.1 or later.

**Independent review:** approved at `ccdd009c9d5c53c1779184f6df59e9dd217f83bb`, no blocking finding. Six of seven broken
variants were caught by named tests; removing only `delivered` was not, and the reviewer does not count it as a gap.
Not checked: full suite, browser, a real terminal.

Open after the review:
- Before 0.48.0 ships: the German texts of the new key, `outcome_unknown` and `partial`.
- Follow-up: `declined` and `card_declined` should get the new text too (no plugin read here sends them for a refund).
- Follow-up in the ZVT plugin: send `cancelled_on_terminal` when the card was not held in time or staff pressed stop.
