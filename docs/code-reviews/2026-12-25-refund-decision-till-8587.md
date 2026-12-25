# A refund is closed only by saying what happened (ut-docs#8587, #8818)

Replaces the behaviour in `2026-12-24-refund-decision-8587.md` where the two differ.

**Why.** Proven on till v0.45.1 with the Stripe plugin 1.16.1 and a fake Stripe: a refund's answer is lost, a manager chooses Mark as handled, and a new refund of the same amount is approved without being sent, or one of another amount is sent on top.

**Decisions**

1. **No Mark as handled for a refund.** The leg closes as Refunded (return recorded), Refunded but not recorded, or Not refunded. Each says on the screen what it does.
2. **Refunds closed with the old button are undecided.** They cannot be told apart from a paid one, so they are listed again and block every other refund of that sale (cash too), never of another sale. This ends 90 days after they were closed: from then on they are not listed and do not block. The clean-up never deletes them, so a clock that once ran far ahead loses nothing. 90 days is how long the till kept a closed leg before, so entries older than that were being deleted already. A payment plugin still finds a later double refund by `refunded_amount`; cash is then not checked. A refund nobody handled, and one a manager closed as refunded without a return, never expire. They hold no plugin update back.
3. **Refunded, not recorded** exists because some returns cannot be recorded (form not kept, fiscal device, sale changed). The till cannot tell what is left, so it refuses the sale's other refunds. Safer than an amount limit, which would let the same article be paid twice.
4. **A recorded return is never taken back.** It is signed, printed, synced and in reports. If the money did not go back, sending it at the provider makes the records right; the screen says so. Every other decision can be changed.
5. **A return can be recorded although the sale has another return since**, if amount, currency and payment are the ones that were sent. Before, one correction after another refund was impossible. A split over several payments is never guessed.
6. **closed_refunds not readable: nothing is sent.** The list names every closed refund of the sale and method, also one on another card payment of the sale, by its event id. It does not say which payment that was: the plugin knows it from its own record. A refund by another method (another plugin) is not in it.
7. **refund_not_sent** has its own text. The "earlier refund never confirmed" text still wins when the till knows of one.
8. **Another till may have booked the same refund.** Before a return is recorded, the till looks for a completed return of the same sale, method and amount, at any time (the clocks of two tills can differ, so the manager sees the time and compares). Left out are a return this till's journal ties to another refund and that was recorded before this one was sent, and a return on another card payment of the sale. A return recorded later under another refund is named: Stripe 1.16.1 answers "approved" for a new refund because it found the lost one, without sending it, so approved is not sent. A main till finds it among its sales, an additional till in its sales copy. If there is one, the row names it and the manager says same or second refund; the answer carries the returns that were shown, and they are compared again under the sale's lock, so one that arrives in between is asked about again. (A sync that lands between that check and the commit of the return, milliseconds, is not caught.) "Same" ties the leg to that return (`manager_same_refund`, `sale_id`). It holds the sale only while that return is not among this till's own completed sales, so an additional till frees it only when it becomes the main till and takes the copied sales over. With several such returns the leg is tied to one this till does not count yet, if there is one.
9. **"Other tills were not checked"** is shown on a main till when a till was not in contact for 2 minutes, and on an additional till when its sales copy is off, paused, behind, failed, or older than 6 minutes. An additional till cannot know that a third till is out of contact with the main till.
10. **A refund made only in part** (`refund_partial`, a split refund) keeps that fact through a repeat and a restart. The plugin does not say how much was sent, so the till cannot book the real part: it would be a guess, on the wrong lines and payments. The row says so, the only booking answer is "The whole amount was refunded", and Not refunded is refused. A refund that till v0.45.1 left half made is not known as one: that version wrote no reason, so its row looks like any refund without an answer and still offers Not refunded. The plugin then compares `refunded_amount` before it sends. An amount per payment in the plugin's answer would need a change of the contract.
11. **Every refund that keeps a sale closed is listed**, however many there are, before the newest 100 other decisions.
12. **A refund the provider confirmed and an old version closed** has its own text and counts as sent.
13. A refund form without an attempt id is asked under the id the journal keeps, so `closed_refunds` names a refund the plugin knows. The till's own form always sends one.
14. The refund screen lists the refunds that block it (amount, method, time, why) and links to the manager's list.
15. No migration: the journal's `reason` column carries the decision.

**Risks to check**

- An older plugin ignores `closed_refunds`: after a wrong Not refunded, Stripe 1.16.1 still pays a different amount on top; after Refunded it approves a second refund of the same amount without sending it. The till cannot see this. Release the plugins first.
- Cash after a wrong Not refunded is not checked by anybody. The button's text and the PIN dialog say so.
- An older version closed a refund while this till's clock was more than 90 days behind: that entry looks old and does not block. It is not deleted, and the plugin still finds it (`refunded_amount`).
- The decision is known on this till only. Another till relies on the plugin (`refunded_amount`).
- The audit row of Refunded is written after the return commits (the return's own audit row and the journal row are there in any case). All other decisions write it in the same transaction.
- A shop with old closed refunds of the last 90 days sees them again after the update.

**Note for PR 3137 (paper for a refused refund, not in this base).** Its slip says "REFUND NOT MADE ... No money was sent back". For `refund_not_sent` that can be false: nothing was sent now, but an earlier refund may have paid the customer. Its `failedRefundSlip` prints only for `refund.error.provider_declined`; before this change `refund_not_sent` had that text, so the slip would have printed. With this change it has its own text and the slip does not print. When 3137 is merged on top: keep that condition, but move the call below the block that turns `declineKey` into `declined_earlier_unconfirmed`. Today it stands above it, so a plain refusal would still print "No money was sent back" for a sale with an earlier unconfirmed refund. Then add a case with `{"decline_code":"refund_not_sent","receipt_text":"..."}` that expects no paper.

**Tests.** `refund_decision_money_test.go`: a fake provider with its own ledger; every case compares paid out, booked on the card and booked in cash, in JPY and GBP, and KWD where a plugin is allowed to take part. `refund_other_till_test.go`: the other till, the age limit, 150 old entries, the list on the refund screen. `refund_real_host_test.go`: a compiled plugin in the WASM runtime against an HTTP provider that pays and hangs up. `e2e/tests/refund-decision-8587.spec.ts`: the screens. Red first:

```
cash refund of 1 = 200, sent 0 more, want refused and nothing sent
demopay refund of 2 = 200, sent 1 more, want refused and nothing sent
refunded = 409, want 200   (correcting Not refunded; a return missing after an approval)
handled = 200, want 409
refunded = 200, want 409   (another till had already recorded the return)
0 rows, want 2             (the refund screen did not say what blocks it)
still listed after 90 days
```

**First independent review (head f00c857c0): not accepted.** Fixed after it, each with the review's probe as a failing test first (`refund_review_8587_test.go`): one refund booked twice when a later refund had taken it over; "same refund" locking the sale for good; a return from a till with a wrong clock not found; a partly made refund without a true answer; the text of `refund_not_sent`; points 11 to 13; the late-arriving return.

```
refunded = 200, want 409                      (one refund, booked under a later one; also: two open refunds, one made)
same refund = 400                             (there was no answer that left the rest refundable)
at once: offers Not refunded, but part was sent
cash refund of 1 = 200, want refused          (clock 91 days ahead, then right again)
held-old keeps its sale closed and is not listed
asked as "d6dc...", kept as "refund:...:9b6e..."
booked as 000000003 although another till's return arrived
```

**Second review (490758e89): accepted, with notes.** Fixed after it: the row and the PIN dialog name the number of refunds the provider must show (as many as listed: the same; one more: a second refund). That number counts every return of the amount on this payment, also one booked before this refund, which is listed too as soon as there is something to ask. A return another refund was already closed as is marked. The whole amount stays in the question of a partly made refund when a return is named. Tests for the outdated answer, the state read again under the lock, the choice among several returns, and a "same" refund not counting as unconfirmed. Not tested: `closed_refunds` unreadable, because an earlier read of the same table refuses first.
