# The first sale of a new signing account (ut-docs#8922, ADR-0241 point 5a)

**Independent review: approved by ad3a97d81f805be1e at bc91e678a620559cfc4df0529471279ab4b6c93a.**

## What changed
- A shop that already takes real sales can prove a new account without switching real sales off. One sale is let through the closed gate: paid only in cash, by staff, on the cashier's basket of the main till, online, without voucher or tip. The start receipt must be accepted, and the connection is checked right before.
- The sale is recorded only when it came back with the complete signature, serial number included, from the account that is still in use. Then the shop is proven and everything is open.
- Otherwise there is no sale. The till says "Give the cash back", keeps the basket, and keeps the attempt in the signing journal, where the owner sees it. The next attempt has a new sale id.
- Any other sale says that one cash sale has to come first. Refunds, cash movements, kiosk and additional tills stay closed.

## Risks
- The provider may have signed a sale the till refused (no answer in time). That is the reason for the journal entry.
- The connection check adds up to 5 seconds to this one sale.
- The new texts are English only and wait for the legal text review.

## Tests
Seen failing first, then passing: the signed sale and an outage after it; no answer, bare approval, missing serial number, no opinion, changed account, failed check, add-on gone; card, split payment, offline, kiosk, additional till, sandbox account, no start receipt; the second attempt. All against a fake signer.
