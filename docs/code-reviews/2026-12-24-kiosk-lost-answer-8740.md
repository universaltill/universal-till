# Review: the kiosk's lost checkout answer (ut-docs#8740)

Date: 2026-12-24. Follow-up of universal-till#3122, from its second independent review. The change then had its own
independent review (of e5c83acc2): no double payment and no lost sale found, five findings, all below.

## Findings and what was done

| Finding | Done |
|---|---|
| Medium. If the kiosk's connection hangs without closing, the waiting window never ends, also after the sale was saved. | The page ends the request after 330 s (the longest card wait is 300 s), shows the existing "Do not pay again" message, and its reset timer starts again. |
| Low. The kiosk checkout has no request id: after a lost answer the browser's resend shows a customer who has paid an untranslated "basket is empty"; after a decline it could start a second card request. | The page sends `X-UT-Tender-Request`, one new id per checkout. The till runs an id once. A copy waits for the first request and gets the same answer: the paid order, or the refusal. |
| Low. No test for the "same cashier" part of the mark on a 409. | Added; it fails when that check is removed. |
| Low. The comment on `TenderResent` is wrong: a first request refused because a basket edit did not finish in time is marked too. | Corrected. |

Found while writing the tests, not by the reviewer: a late copy that arrived when the next customer already had items
in the basket checked out **that** basket. The request id closes this too.

## Independent review of the change

| Finding | Done |
|---|---|
| Must. After a dropped connection a paid customer sees a UUID as the order number: the sale is read on the cancelled context of the first request. The author's driven run showed it and he missed it. | The whole checkout runs on a context that a drop does not cancel. The unit test cancels the first request and compares the number with the saved sale; the browser test cuts the connection and wants a short number. |
| In counter mode a lost answer speaks of a card payment. | Its own text, "We could not confirm your order. Please ask at the counter before you order again", also for a table guest whose session has ended. |
| "Place order" on an empty basket, or without an answer for 330 s, shows nothing. | The same text. "Place order" cannot be tapped twice while it runs. |
| A first request that arrives after the page gave up runs on whatever basket is there. | The page tells the till that the id is given up (`X-UT-Tender-Lost`), and repeats that until the till has it or the kiosk resets. The till then refuses that id. Like the cashier's spent ids, it is never dropped to make room. |
| Two mutations survived: the replayed headers, and evicting the newest answer. | A test for each. Nine mutations of the new code were tried again; the tests catch all nine. |

Found by the new tests: in counter mode an order whose connection dropped was not placed at all ("failed to place order").
The same context change fixes it.

## Choices

- The answers are kept beside the route (`kiosk_checkout_answers.go`), not on the basket engine as for the cashier.
  A table guest's engine is removed when the order completes, so a copy would then meet the walk-up basket.
- An answer is shown only for its own id: 128 random bits, new for every checkout, known only to the page that sent
  it. Kept in memory for 30 minutes, at most 256; a running request is never dropped.
- A copy is recognised before the rate limit. After a 429 the page offers the payment methods again, which must not
  happen when the first request may have paid.
- An empty basket is refused with no text; the page shows its own translated message. Opening the payment window on a
  basket the till no longer has says "Do not pay again" too.
- A request without the id (a page loaded before an update) is not protected against a copy, as before.

Red first: each new test was seen failing for the reported reason, except `TestKioskAnswers_NoAnswerAndLimits_8740`,
which covers the new code's own limits.

## Driven run

Throwaway till and data dir, kiosk reset 60 s, test plugin approving after 90 s, Chromium, a proxy between them.

| Run | Result |
|---|---|
| Connection cut 3 s after the tap | Chromium resent the checkout with the same id; the window still waited at 78 s; "Order placed" when the customer had paid; one sale, one card request. The first time this run was wrong and passed: it showed the sale's internal id as the order number. Repeated after the fix with the number compared to the saved sale: both 1. |
| Connection cut when the till answered (only the answer lost) | Resent with the same id; "Order placed" within a second with the saved number; one sale, one card request. |
| The till answered but the connection hung open | Still waiting at 320 s; "Do not pay again" after 330 s; back at the start 60 s later; one sale, one card request. |
| The checkout itself held back and delivered after the page gave up, with the next customer's item in the basket | Refused with 409; no card request, no sale, the basket kept. |

Card requests were counted in `payment_leg_journal`. A resend after a decline is covered by a unit test only: the test
plugin always approves.

## Known limits

- If the till restarts between the payment and the copy, the id is gone. The basket is empty then, so nothing is
  paid again, and the customer sees "Do not pay again".
- If the resend fails as well (the network is down), the kiosk shows "Do not pay again" at once while the customer may still
  be on the card machine. An approval before the kiosk resets is saved as a sale, so a cashier who looked in the
  Journal too early could charge again. Not changed here; approved as ut-docs#8785.
- If the kiosk cannot reach the till at all until it resets, the till never hears that an id was given up.
- A new checkout from another page while a payment runs is refused, as before.
