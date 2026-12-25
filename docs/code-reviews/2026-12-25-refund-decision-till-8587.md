# A refund is closed only by saying what happened (ut-docs#8587, #8818)

Replaces the behaviour in `2026-12-24-refund-decision-8587.md` where the two differ. **The section "Third review: the typed total" at the end replaces points 1, 8 and 10 and everything here about "same refund" and counting returns.**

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

## Third review: the typed total

The fourth review below changes two rules of this section: one field per payment, and a lower total is unclear.

**Third review (85b1d3b42): not accepted.** The number of returns the till named could be wrong: it counted another till's return on the sale's other card payment (two pieces left, cash for three was accepted), it did not mention one earlier own return (one refund booked twice), and with two open refunds that were both made no number fitted.

**Now.** The manager enters one number: the total the provider shows as refunded for the sale, all card payments together, pending ones too. `refund_total.go` compares it with what is recorded:

- *Recorded* = the completed returns of the sale paid back by any payment method of the same plugin (own sales, and on an additional till the sales copy, each return once), plus the refunds closed as "Refunded, but not recorded here".
- The rest is looked for among the sale's open refunds, every combination. Equal to *recorded*: nothing is missing, closed as `not_refunded` (until the fourth review also when it was less). Fits only with this refund: recorded. Fits only without it: closed, and the other one is named by its amount. Fits both ways, or not at all: nothing changes and the unexplained amount is shown.
- Equal amounts can stand for each other: the first one answered is recorded, the next one is compared with the new total. The books are right in total, though the return may carry the other refund's articles.
- Refunds the provider confirmed count as made; one closed as nothing missing is looked at only when nothing else fits; one made in part can explain any amount up to its own. More than 12 open refunds on one sale are never weighed.

**Choices**

- The recorded total is shown only after the manager typed one. The row lists the known returns by receipt, till and time, without amounts.
- The PIN counts only for what its window said (`total_seen`: typed total, recorded total, result). All three are compared again under the sale's lock, and once more by the refund handler; a difference is a 409 and asks again. A sync that lands between that last check and the commit, milliseconds, is not caught.
- Other tills not checked: when the typed total is above the recorded one, the manager must tick that he looked there, also when this refund would only be closed (an unknown return plus this refund can add up to another open refund). A shop with one till never sees it. Without a difference no return can be unknown, so no tick is asked.
- A return known only from the copy keeps the sale closed on that till (`manager_not_refunded` with the return's id in `sale_id`), because what is left is not known. It frees itself when the return is among the till's own sales.
- "Refunded, but not recorded here" is offered for a refund made in part, for one that cannot be recorded, and after totals that did not answer. It holds the sale.
- A refund the provider confirmed to the till needs no total. The one-word answers are refused for all others.
- Old answers stay readable: `manager_refunded`, `manager_not_refunded`, `manager_resolved`, and `manager_same_refund`, which only unreleased builds wrote.
- The audit row has both totals and the known returns.

**A total that is too low is believed.** The text and the PIN window say that the customer can then be paid twice in cash. A plugin asks the provider before it sends.

**Plugins.** A refund that is recorded under another id is now closed as `not_refunded`. Stripe up to 1.16.3 then refuses every later card refund of that payment, also when the booked total explains all the money; the plugin and the contract (ut-docs PR 8823) are being changed for it. The till may ship without that: the refund is refused, not paid twice, and cash works.

**Open: `refunded_amount` for payments that are not refunded now.** Both `closed_refunds` and `original_payments[].refunded_amount` are sent. The second only for the payments listed, so on a sale paid with two cards an older refund on card A, made and closed as `not_refunded`, keeps blocking a refund to card B alone. Listing card A as well is not possible: the contract says that payments that get nothing are left out and every listed `refund_amount` is above 0, and Stripe 424cfd3d7 (`planLegs`), SumUp 401b493 (`planLegs`) and Dojo 1d4ea3c (`planLegs`) refuse the whole refund as `invalid_refund_amount` otherwise. Without any `refund_amount`, Stripe and SumUp would choose a payment themselves and Dojo refuses. Not built. The shape needed is a new optional field beside it:

```json
"booked_refunds": [
  {"transaction_ref": "pi_A", "refunded_amount": 240},
  {"transaction_ref": "pi_B", "refunded_amount": 0}
]
```

On `.refund` only, never on a reversal; one entry for every payment of the sale by this method that has a `transaction_ref`, also those refunded now; an entry is left out when the till does not know the amount for that payment, and the plugin must then not compare; not part of the event id; never a payment to refund. The plugins read it where they read `refunded_amount` today (Stripe `booked`, SumUp `bookedOn`, Dojo `booked`), and a plugin with no record of a closed refund looks at these payments too.

**Order of work.** The new code was written before its tests. The tests were then run against 85b1d3b42 in a worktree of its own. Red there:

```
booked 120, the provider paid 240                 (the other till's return was on the other card)
one booked: booked on the card 120, want 240      (two open refunds, both made)
total 0.50 = 200, want 409                        (an amount that fits nothing)
booked 120, want 240                              (a method of another provider is not counted)
total 2.40 = 200, want 409                        (other tills not checked)
refunded = 200, want refused                      (a bare word booked a return)
corrected: booked on the card 0, want 120         (old answers)
audit rows = 0, want 1
web/locales/en.json has no "pay.attention.total.summary_none"
```

Much of that red only says that the typed total did not exist yet. 26 mutants of the new code and of the older guards are all found by the tests (two only after a test was added; three had to be repaired before they built or applied). The "other tills not checked" rule for a refund that would only be closed, and the lookup through the plugin's own entries, were red on the new code first.

**Tests.** `refund_total_8587_test.go` (the reviewer's four probes, the seven cases where a total could mislead, the field, both totals changing before the PIN, old answers), `refund_total_test.go` (the comparison alone). Older tests that answered with one word now answer with the matching total.

## Fourth review: one total per payment

**Fourth review (ad6f3abe8): the rule is right, two holes.** A total lower than what is recorded freed the sale, and on a sale paid by two cards the total of one card could match by chance. In both, cash was then paid twice.

**Now**

- **Less than recorded, on any payment, answers nothing.** Nothing is closed or booked, and the text does not say what is recorded. A sale where it stays lower for ever has a recorded return that was never paid: the way out is to pay it in the provider's dashboard, then the totals agree. The till never opens such a sale by itself. Refunds the provider confirmed to the till count here too.
- **One field per payment of the sale at the provider**, named by amount (counted the tip twice until the fifth review), card ending, time and the end of the provider's reference as far as they are stored. Every field must be filled, and every payment must be explained, or the whole answer is unclear. A sale with one payment has one field, as before.
- **A refund is recorded on the payment where it is missing.** One that was sent to a known payment only counts there. One whose payment is not known is recorded where exactly its amount is missing, if that is one payment. A split refund is recorded when exactly the parts are missing that the refund form would make now. Anything else is unclear.
- **Another till's return does not say which card it was on.** It may be on any of them; the till answers only when every reading gives the same result.
- The dialog's text is made each time it is shown, also after a wrong PIN, and what it stands for (typed and recorded per payment, result, where to record) is compared before the PIN is looked at, under the lock, and by the refund handler.
- The texts say that a card refund may have to wait 10 minutes, and, only in a shop with several tills, that a return made there in the last minutes may not be here yet.

**Follow-up, not in this change:** `refunded_amount` only for the payments refunded now (see "Open" above).

Red first, at ad6f3abe8:

```
total 0 = 200, want 409                                 (lower than booked)
1 fields, want 2
booked the refund that was not made                     (equal refunds on two cards)
0|1.20: booked per card 0 0, want 0 120                 (card not known)
total 2.40|1.20 = 409, want 200                         (split over two cards)
total 0|0 = 200, want 409                               (another till's return is nowhere)
the dialog speaks of Mark as handled                    (after a wrong PIN)
```

**Note.** `guard-docs-shots-determinism.sh` takes all pictures again in the working copy; it is not a read-only check.

## Fifth review: accepted, five small changes

**Fifth review (75c266437): may go into the release train.** No high finding is left. Changed after it:

- **The field always names the payment**, also when there is only one: amount, method, the plugin's name, card ending, time, end of the reference. When the sale was also paid another way, a line says to leave that out. Before, a sale paid through two providers did not say which one to open.
- **A return whose method has one payment in the sale is counted on that payment**, on every till. The refund handler keeps no payment for such a return, so a sale paid by a reader and by a tap at one provider counted it as "payment not known", and a total that was too low was accepted.
- **The amount that names a payment is `payments.amount`**, which has the tip in it already.
- **"Refunded, but not recorded here" is offered after an unclear total, not after one that is too low.** A refund that was made in part, or that the till cannot record, still has it in its row from the start.
- **A payment the provider cancelled counts as refunded in full**, also if it shows 0: said in the form, in the "less than recorded" text and in the help.

Left as it is: two open refunds whose payment is not known, both made, stay unclear (safe; only from versions that kept no form).

Red first, on the code of 75c266437:

```
the field does not name "£3.60", "Reader card", "Demo Provider"
total 1.20|0 = 200, want 409                (two methods of one provider)
cash for 3 pieces, 2 are left
the payment of 2.90 is not named by 2.90
offered after a total that is too low
```

42 deliberate faults were put into the code. Two more tests came from it: a refund that is missing on one or another payment is unclear, and a refund the provider confirmed counts although it has no return yet. Two faults were not found by a test until the sixth review: leaving out, at the PIN, the comparison with what the dialog said, or the question about the other tills. `refund_total_lock_8587_test.go` finds both now.

## Sixth review: accepted

**Sixth review (61f3e91d0): accepted**, no fix needed before the release train. Three low notes:

- N1, done in the train: the reviewer's probe is a test (`TestRefundTotal_ChangesWhileWaitingForTheSaleLock`). It changes the data while the PIN request waits for the sale's lock. With either fault put back, it fails (200 instead of 409).
- N2, later: a cancelled payment with a tip. The text says to enter its whole amount, but the till then finds the tip unexplained. Nothing changes and the sale stays closed; the way out is "Refunded, but not recorded here".
- N3, known limit: two cards of the same method and another till's return, which does not say which card. A total that is too low on one card cannot be told from a true one. A real fix is to sync the payment of a return.
