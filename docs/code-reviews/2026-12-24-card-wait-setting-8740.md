# Review: the shop chooses how long the card machine waits (ut-docs#8740)

Date: 2026-12-24. universal-till#3122, with ut-cloud#1470 and the card plugin 0.4.3. Reviewer: independent, not
the author. The setting itself is correct (2, 3 or 4 minutes, default 4; the deadline and the value in the
payload are the same number; a bad stored value means the default and never fails a payment). The reviewer ran
throwaway tills with a plugin that approves after 90 s and found that other timers cut into a long wait. All
three problems were there before, with the 2 minute wait.

## Findings and what was done

| Finding | Done |
|---|---|
| A. The dead code guard reports `WasmRuntime.timeoutFor` (CI red). | Removed. Its tests ask `callDeadline`, which sets the real deadline. Not added to the baseline. |
| B. The self-order kiosk resets after 60 s during a card payment; the approved payment is then reversed, no sale. | The reset timer stands still while `POST /api/self-order/checkout` is open and starts again on the request's `loadend`, so after an answer, an error and a lost connection alike. Touches do not restart it meanwhile. The window says it waits for the card machine. |
| B. Cancel in that window only closed the window. | Not offered during a payment, nor the exit link or Escape. The till's payment cancel needs a signed-in cashier and stops every waiting payment of the till, so an anonymous kiosk must not reach it. The customer cancels on the machine. After a lost answer no second payment is offered in that window. |
| C. The auto-lock ends the session during the wait (server, through the page's own polls) and the cashier finds a basket that looks unpaid. | A session does not idle-lock while its own `POST /api/pos/tender` handler runs; its end refreshes the session once. Tests: polls alone still lock, another session's tender, another long request and a GET protect nothing, an idle session cannot start a tender, Lock and a revoked session stay final. |
| C. The page's timer did not pause for a split payment. | It pauses while `utTenderPending()` is true. |
| D. After a dropped connection the page gives up after 60 s although the till answers "pending". | 60 s is now the limit without an answer; "pending" is followed up to 330 s after the loss. ADR-0277 fixed the 60 s, so it gets an amendment in ut-docs. Three tests that expected "pending" to end after the short limit set the new limit short too; new tests: it goes on past 60 s, it still ends, silence after "pending" still ends. |
| D, found in the driven run, not by the reviewer: after a real cut Chromium resends the POST by itself. The till refused the copy with 409, and the page took that for the answer: no check, the Pay window open as if nothing ran. Tests with `route.abort` cannot show this. | The till marks such a 409 (`X-UT-Tender-Resent: 1`, same id and same cashier, not a spent id) and the page starts its check. Go test, and two browser tests that cut the socket (single and split). |
| E. A wait above 2 minutes needs a newer card plugin. | Said in the help (payments), without a provider name. |

Red first: every new test was seen failing for the reported reason before its fix, except three guards that were
already green (kiosk after a refusal, silence after "pending", an idle session's tender).

## Driven run

Throwaway till and data dir, auth on, auto-lock 1 minute, kiosk reset 60 s, test plugin approving after 90 s,
Chromium; the connection cut at TCP level 3 s after the tender.

| Run | Result |
|---|---|
| Cashier, card | No lock and no 401 during the wait; receipt after 90 s; one sale, card 1.20; locked about 60 s later. |
| Cashier, split: cash 0.50, card 0.70 | The same; one sale, two payments. |
| Kiosk | Still on the payment window at 77 s; "Order placed" after 90 s; one sale; then back to the start by itself. |
| Connection cut, card | "Checking with the till" still shown 72 s after the cut; the receipt came when the customer paid; one sale. |
| Connection cut, split | The same; one sale, two payments. |

## Known limits

- A split payment with two card lines can take longer than 330 s; its lost-connection check then ends in "cannot tell, look in the Journal".
- When the kiosk itself loses the answer, its reset timer starts again (as asked) while the customer may still be
  on the machine. The start screen then abandons the order and an approval that comes later is reversed. The
  window has told the customer to see the cashier.
- Opening the kiosk start screen by another route (a second browser on the same till) still abandons a running kiosk payment.

## Not checked by the reviewer

- A real card machine or the provider sandbox at 3 and 4 minutes. Every long wait so far is a test plugin or a unit test.
- How long the provider keeps its own payment request alive; if it expires before 4 minutes the machine ends the
  payment earlier than the shop chose.
- Two real tills syncing the setting between them.
- The settings card on a phone and in a right-to-left language.
- A plugin update or a till crash during a long wait.
