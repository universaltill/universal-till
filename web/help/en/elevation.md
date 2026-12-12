---
id: elevation
title: Manager approval on the spot
section: Connecting & extending
order: 341
public: true
summary: When a screen tells you manager approval is required, a manager or admin can approve it right there with their PIN — no need to sign out and back in.
keywords: [pin, approval, manager pin, override, elevation, permission]
---

# Manager approval on the spot

Some actions — changing a permission, promoting a till, running a backup,
running or reprinting the end-of-day report, creating a user or changing
someone's PIN or role, and others — need a manager's or admin's say-so.
If your own account isn't
allowed to do one of these, the screen doesn't just refuse: it opens a small
PIN prompt right there.

## How to use it

1. Try the action as normal. If your role isn't allowed to do it, a dialog
   appears asking for a manager's or admin's PIN instead of a plain error.
2. Have a manager or admin type their own PIN into that dialog and confirm.
3. If the PIN is correct and that person is actually allowed to do the
   action, it goes ahead right away — as them, not as you. Nobody signs out
   or switches accounts.
4. A wrong PIN, too many attempts, or a PIN that belongs to someone who
   still isn't allowed to do that particular action all show a clear reason
   in the same dialog, so you know what to try next. To back out instead,
   tap Cancel or press Esc: nothing is done, and you're back on the field
   or button you started from. While the PIN is being checked, the buttons are
   greyed out, a spinner shows, and Cancel waits for the answer.
   If the connection drops while it's being checked, or the till doesn't
   answer within 30 seconds, the dialog closes with a
   message that the action may or may not have been done: check before you try
   it again. Nothing is retried for you. A backup or restore you approve
   here is never cut off this way: it waits for the till's answer.

## Your own PIN on a second till

On a till that follows a main till, the main till can also ask you to confirm a Users or Settings change with your own PIN, in a box titled **Confirm with your PIN**; see [Several tills](/help/multitill) and [Users](/help/users).

## Prompts on the sell screen

Three things on the sell screen ask for a manager's PIN when the signed-in
person's role doesn't allow them. The prompt says exactly what is being
approved, and the sale is left alone until the PIN is entered:

- **Lowering a line's quantity** (the − button, a smaller number, or 0): needs
  the Void, comp & waste permission.
- **Raising a line's discount** (the discount box under the quantity): needs
  the Discounts permission. Lowering or clearing a discount never asks.
- **New Sale** on a basket that holds anything with a price: needs the Void,
  comp & waste permission. An empty basket, a basket of free items and **New
  Customer** after a payment never ask, and neither does putting a recalled
  order back on hold.

If the sale changes (a line is edited or a scan comes in) while the PIN
prompt is open, the approval is not applied: the basket says it changed and
you start again. Scanning a promo code never asks for a PIN. A PIN approves
only what the prompt showed, and only once: if anything in the request
changes, or the prompt is left open for more than a few minutes, the till
asks for the PIN again.

## What gets recorded

The action is journaled as done by the approving manager or admin — the same
as everything else in the audit trail (Reports → Audit). The account that
was originally blocked is also kept on that same record, so the full story
of who tried it and who actually approved it is never lost, even though
today's Audit screen shows the approver's name as the entry's actor.
