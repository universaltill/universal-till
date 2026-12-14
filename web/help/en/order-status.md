---
id: order-status
title: Order status (kitchen progress)
section: Everyday selling
order: 45
public: true
summary: "Mark each order's progress — preparing, ready, collected — with one tap, so everyone can see where an order is."
routes: [/orders, /orders/{receipt}]
keywords: [orders, kitchen, preparing, ready, collected, cancelled, status, scan, collect]
---

# Order status (kitchen progress)

Mark each order's progress — preparing, ready, collected — with one tap, so everyone can see where an order is.

## How to use it

1. Open **Order status** (bell icon) in the rail on the sale screen, or from the ☰ menu. This is the *active* queue: recent, still-in-progress sales are listed newest first, each with its current status.
2. Scanning a customer's receipt barcode at the sale screen also opens their order directly, if it hasn't been collected yet — with the same one-tap **Collected** button, and a link to Refund if that's what they actually need instead. A receipt that's already collected, or was never tracked, opens Refund directly, exactly as scanning any other finished receipt does; a cancelled order, or a sale that never completed, just says so on the sale screen.
3. Tap **Preparing** when the kitchen starts on an order, **Ready** when it can be picked up, and **Collected** when the customer has it. Any operator can do this — no manager PIN needed.
4. Every change records who made it and when, next to the status. The number shown is the short order number your customer was given (see below) — tapping it opens the full receipt in the Journal, except for an order shown here because it was taken on a *different* till (see the note below), where the number is shown but isn't a link, since this till doesn't hold that receipt itself.
5. **Cancel order** marks an order cancelled. It works at any point until the order is collected; a collected order can't be cancelled.
6. Marking an order **Collected**, or cancelling it, removes it from this list right away — it's done, so it stops taking up space in the active queue. Nothing is deleted: the receipt, every status change, and who did what stay exactly where they always did, in the Journal.
7. An order's status only ever moves forward (Collected and Cancelled are the end of the line). Tapping an earlier step by mistake (or a second till reporting an old status after being offline) changes nothing — the till just keeps showing the later status. That's deliberate, not a fault.
8. Orders from sales made before this feature (or that nobody has tapped yet) show **Not started** — nothing changes for them until someone taps a status.

## Notes

- The list refreshes itself every few seconds — new orders (including ones placed on the self-order kiosk) appear without reloading the page.
- If a kitchen ticket or receipt could not be printed — a printer out of paper, unplugged, or offline — the order shows a ⚠ warning next to its status, so a paid order (for example from the self-order kiosk) is never silently lost. A kitchen ⚠ means the kitchen never received the ticket: fix the printer, then press **Resend kitchen ticket** next to the warning to send it again — no need to leave this board. A receipt ⚠ clears as soon as you fix the printer and reprint that receipt from the order's page in the Journal.
- When several tills are linked, every till shows and updates the whole shop's orders through the main till while it is reachable — not just the till that took the order. A till that can't reach the main till keeps working with its own local list, and shows the shared board again as soon as the connection is back — but a status change made *while disconnected* isn't sent anywhere else: as soon as that till reconnects, its screen switches back to the shared board and any tap made while it was offline can visibly disappear from that screen (a manager who taps Ready on a genuinely offline till should double-check it once the till reconnects). A brand-new order also doesn't appear on the shared board — even on the till that just took it — until it's finished syncing to the main till, normally a few seconds.
- Everything here works fully offline, like the rest of the till.
- This screen is the foundation for what's coming next: a kitchen display, customer pagers and order-tracking will all follow the same statuses.

## Order numbers

Every sale keeps two numbers, and they do different jobs.

- The **order number** is the short number your customer waits for. It is usually just digits; a sale made while a till could not reach the main till starts with that till's letter, for example **B12**. It is printed large under the shop name on the receipt, shown large on the receipt screen, the kitchen ticket, this list, the order-tracking page and the self-order confirmation, and it is also in the Journal.
- The **receipt number** is the permanent number used for refunds and reports. It stays small, keeps its prefix (for example **1-000000042**) and is the one the barcode scans. It is never reused, not even after you clear the transaction history.

While your tills are connected, the main till gives out one running order number for each location: 1 to 999, then round again, skipping any number an open order still holds. Every till, kitchen screen and customer monitor shows the same number. If an additional till cannot reach the main till for a moment, it never waits: that sale gets the till's own letter and count, for example **B12** (till 2 is B, till 3 is C, and so on; 1 to 99, then round again). An additional till without a till number of its own is given the next free one by the main till the first time it reaches it; before that, an offline sale uses a plain number from its own range. When the connection is back, the till returns to the main till's numbers. A number once given is never changed, so **B12** stays **B12** on the receipt, the kitchen ticket, the monitor and in the journal. The shared numbers start at the first till close after every till in the shop has been updated; until then each till keeps its own range of 100. A shop with only one till keeps numbering 1 to 99, then round again. The receipt number is not changed. In **Settings → Order numbers**, choose whether order numbers, letter numbers included, start again at 1 after each till close (the default) or keep counting and only go round again at the top. Changing it only affects new sales.

To find a sale in the **Journal**, type either number in the search box: the receipt number, or the order number the customer holds. An order number can come up for more than one sale over time, so check the time shown beside it.
