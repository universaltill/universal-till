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

## Independent review, round 2 (of 3c84da526)

| Finding | Done |
|---|---|
| Medium. Detaching the whole request from its connection let a checkout that reaches the till after the kiosk gave up and reset run and pay (a full POST, then a closed connection: 1 card request, 1 sale). | The request keeps its own context. Just before the payment or the order starts, the till refuses (409) when the connection has closed, when the request is past its deadline, or when it was made for another basket; only from that moment is it detached. Nothing is charged or placed then: a card customer gets "please try again" with the payment methods of the basket as it is now, a pay-at-counter customer "ask at the counter". |
| (same) Bind the request to its basket. | The picker's form carries `basket`, a hash of the basket's payment attempt id (never the id, which keys card requests). It changes when the basket is reset for the next customer; a window drawn after a failed payment carries the new one. |
| (same) A deadline from the kiosk. | `X-UT-Tender-Deadline`, in the till's clock: the page gets the till's time with the page and adds 30 s to the tap. The reviewer asked for sent time plus 330 s; 330 s is the whole wait, 300 s of it on the card machine, so a payment that starts 300 s late would run on after the page stopped waiting. 30 s is the part of the window that is not card wait. A deadline more than 35 s ahead is refused as well. |
| (same) Half-close test against a real server. | `TestKioskCheckout_HalfClosedConnectionPaysNothing_8740`: a real TCP client sends the whole checkout and half-closes; the till sees its context cancelled and starts nothing. The counter test now wants "ask at the counter" with nothing placed. |
| Low. One address could fill the 256 given-up ids in about 13 minutes; a real "given up" then got 409 and the page did not ask again. | A given-up id leaves after 10 minutes (the deadline refuses a late checkout anyway), each address keeps only its newest 8, and the page asks again on 409. |
| Low. A second screen on the same basket said "could not confirm, do not pay again" although nothing happened. | The till marks that 409 (`X-UT-Kiosk-Busy: 1`); the page shows "This order is being completed on another screen right now. Please wait a moment, then try again." and the choices again, unless it has a checkout of its own running (a double tap). |
| `selforder.counter.order_unknown` is English only. | As CLAUDE.md asks: English in `en.json`, its description in `en.meta.json`; other languages come only through Weblate and are never added in a code pull request. Requested in ut-translations#39, with the new `selforder.checkout.busy`. |
| (tests) | Red first for each item, in Go and in the browser (the page without its change: no deadline header, no busy notice). Fourteen mutations of the new checks were tried; the tests catch all fourteen, after two more tests were added for the two that first survived (an order detached only after the start, and a given-up id leaving by its own age). |
| webkit-phone failed in `phone-orders-cards-3357` (cashier `/orders`, `htmx:sendError`). | That spec drives only the cashier screen, which this change does not touch; the same job passed on other pull requests the same evening. Run again with this push. |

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

## Round 3 (follow-up PR)

Six items from the coordinator's review of universal-till#3130, each with a failing test first.

| Item | Change | Red seen |
|---|---|---|
| 1. A clock step or a stale page sends a deadline the till refuses for good | Every checkout answer carries `X-UT-Till-Now` (unix ms), stamped when the answer is written; a copy gets its own. The page re-syncs its offset from it. `Cache-Control: no-store` on the self-order page. | `TestKioskCheckout_RefusalsCarryTheTillTime_8740`: header empty; `TestKioskShopPage_NotCachedAndPinsTheWindow_8740`: Cache-Control empty; browser test "a refusal carries the till time": second deadline 29988 ms ahead, want more than 600000 (till clock ten minutes ahead). |
| 2. The page waits 330 s; a start near 30 s plus a full 300 s card wait ran past it | `PAY_MAX_MS` 360000 (ut-docs#8785 keeps asking after that). | Same page test. |
| 3. Mutants m16, m23, m21 survived | Tests pin the 30 s window and 5 s slack (a deadline 35.5 s ahead refused, 34 s paid), the second check reading the clock again (the hook sleeps after the first check, the second refuses), and the 409 when the given-up table has no room. | m16 (31 s), m16b (6 s slack), m23 (clock read once), m21 (204 instead of 409): each killed by its test. |
| 4. A request without the id, or with a malformed one, skips the deadline and basket checks | A malformed id is refused (400, nothing paid), after the rate limiter. A missing id still checks out (pages loaded before this release); required from the release after this one: ut-docs#8808. | `TestKioskCheckout_MalformedIdPaysNothing_8740`: 200 "Order placed", one sale. |
| 5. Counter mode: a drop just before the start said "ask at the counter" though nothing was placed | The counter confirm is shown again with "please try again" and Place order. | `TestKioskCounter_DroppedBeforeTheOrderPlacesNothing_8740`: the unknown-order text. |
| 6. About 32 addresses could fill the given-up table | At the cap a given-up id goes first, the busiest address's oldest; only then the oldest kept answer. | `TestKioskAnswers_FullTableEvictsTheBusiestAddress_8740`: no room made. |

Independent review (Fable, reading only):

| Finding | Outcome |
|---|---|
| High: the till time was stamped when the request arrived, so a decline after a long card wait made the next tap's deadline already late | Fixed: a writer wrapper stamps it at the first write. `TestKioskCheckout_TillTimeIsWhenTheAnswerIsWritten_8740` (decline after 1.5 s) failed first: header 1.5 s before the card answered. |
| Medium: the second-check test refused at the first check | Fixed: the hook sleeps on the second call and the test asserts two checks. |
| Low: a full table dropped a kept answer (an order number) before a given-up id | Fixed: `pruneLocked` drops a given-up id first. `TestKioskAnswers_GivenUpIdsGoBeforeKeptAnswers_8740` failed first. The round 2 test that pinned the old rule became `TestKioskAnswers_EvictsGivenUpThenTheOldest_8740`. |
| Low: many sources (IPv6) win the tie-break against the kiosk's own given-up id | Accepted: the deadline and the basket token still refuse a late checkout. |
| Low: the malformed-id 400 ran before the rate limiter | Fixed: it runs after. |
| Nit: comment still said 330 s | Fixed. |

Mutants on the round 3 code: 11 first, then the changed ones again after the review fixes; all killed (list in the PR).

### Brought to main after v0.46.0 (2026-12-26)

The round 3 tests were run against main at fd6c159ae before the code was added. Eight failed. None of them shows a second
charge for one basket: the protection against paying twice (one run per request id, "Do not pay again" after a lost answer,
the deadline and the basket check) came with universal-till#3130 and is in main. What fails on main:

- after a step of the till's clock against the kiosk's, or on a page kept too long, every checkout is refused with "please
  try again" until the page loads again. Nothing is charged. A kiosk on the till's own device shares its clock;
- the page stops waiting after 330 s. A payment that starts near 30 s and uses the full card wait (285 s at the default)
  comes close to that; the customer would then read "Do not pay again" although the order was saved;
- in counter mode an order that was not placed says "ask at the counter";
- a malformed request id is accepted and pays without the deadline and basket checks. No page of ours sends one;
- about 32 addresses can fill the table of given-up ids.

**Changed after the independent review (2026-12-26).** A finished order is never offered to the next customer: a checkout that names another basket than the one on the till gets
the message to ask at the counter and nothing to tap, also when it is late as well. "Please try again" stays for a closed connection and a missed deadline on the customer's own basket.

Independent review of this step: pending.
