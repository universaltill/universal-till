---
id: channel-orders
title: Online orders
section: Everyday selling
order: 16
public: true
summary: "Orders taken on your web shop or marketplaces and recorded on this till: what was ordered, how it is progressing and what it did to your stock."
routes: [/channel-orders, /channel-orders/{id}]
keywords: [website order, order for pickup, pay at the counter, sold out, pause orders, delivery order, delivery platform, delivery board, new delivery order, countdown, accept by, chime, sound, mute, pickup code, kitchen display, collection, kitchen, rejected, preparing, ready, collected, online orders, alert, new online order, notification, web shop, webshop, marketplace, channel, shopify, order number, refund, restock, stock, not a sale, accept, pick, pack, ship, tracking, cancel, discount, discount code, promotion, campaign]
---

# Online orders

Orders taken on your web shop or marketplaces and recorded on this till: what was ordered, how it is progressing and what it did to your stock. They are not till sales.

## How to use it

Orders appear here only after your shop has added the channel's plugin in my. (Plugins > Add to my shop) and connected it. Nothing is added by default. See [Cloud plugins](/help/plugins#cloud-plugins).

1. Open **Online orders** from the ☰ menu. The newest order is first. Each row shows the order number, when it was placed, the channel it came from, its status, how many lines it has and the total.
2. Tap an order number to see its lines: item, SKU, quantity, unit price, the line discount (for all its units together; the column shows only when a line has a discount), how many units were refunded and how many of those went back into stock. Below the lines, **Items** is the lines added up before discounts, **Line discounts** adds up the line discounts and **Order discount** shows a discount the shop could not put on one line, so the items, discounts, shipping and tax add up to the total. These rows show only when the order has a discount. A line marked **Not matched to an item** has no item here, so your stock was not changed for it; the till also raises a problem you can see on the back-office page.
3. Stock goes down by the quantity ordered when the order is recorded, even if that takes an item below zero (the till warns you). A refund that the channel marks as restocked puts those units back. Customer details are never stored: only the customer's country is shown.
4. **Accept an order.** The **Actions** block is at the top of the order. A new order offers **Accept order** (accepting is your promise to the online shop) and **Cancel order…**. Tap **Accept order**.
5. **Pick and pack.** **Mark as picked** and **Mark as packed** are optional; use them to keep the shop informed. Once an order is accepted you can also skip straight to shipping.
6. **Ship it.** **Ship order…** opens a small form: enter the carrier and, if you have them, the tracking number and the tracking link (a full web address starting with https://). Then tap **Mark as shipped**.
7. **Cancel it.** **Cancel order…** opens a form: choose a reason, decide whether the items go back into stock (ticked by default) and tap **Cancel this order**. This also cancels the order at the online shop and cannot be undone. A shipped order cannot be cancelled.
8. **Waiting to be sent.** After a tap, a dashed chip such as **Shipping not sent yet** appears and the status stays as it was. The action is saved on this till and sent to the online shop as soon as the till is online. The status changes when the shop confirms it, and stock changes only then.
9. **If the shop says no.** A notice tells you why (for example, the order was already cancelled) and the order shows **Not accepted** in the list. Tap **Dismiss** once you have read it. If the online shop cannot take a shipment or a cancel automatically, the notice asks you to make the same change in the online shop's own admin.

## The alert for new online orders

The till can tell you when a web shop order arrives. It is off until you turn it on: open **Online orders** on the main till and tap **Turn on alerts for new online orders** (this needs permission to change settings). Only the main till can show it.

- A strip appears at the top of every screen of this till: **New online order** with its number, or how many are waiting. Everyone signed in sees it. It never stops a sale.
- It stays until someone accepts or cancels the order, here, in my.universaltill.com or in the online shop. Looking at the order does not clear it. If the online shop refuses the accept, the alert comes back. An order that was partly refunded before anyone accepted it stays too: the rest is still to be sent.
- **Open** shows the order, or the list when several wait. People who may not see Reports are told to ask a manager.
- A new order sounds once. **Sound for new orders** on the delivery board also silences this. If the browser blocks sound, it plays after you touch the screen.
- The strip shows the order number only, never a customer's name.

## Delivery orders

Orders from a food delivery platform appear in the same list, marked **Delivery** or **Collection** on the order. They follow their own steps: **New**, then **Accepted** or **Rejected**, then **Preparing**, **Ready** and **Collected**. An order can also be **Cancelled** by the platform.

### The delivery board

When this till has delivery orders, **Online orders** shows two links at the top: **All orders** (the list above) and **Delivery**, the delivery board. Anyone signed in to the till can open the board; the list of all orders stays with the people who may see Reports.

- The board has four columns: **New**, **Preparing**, **Ready** and **Collected**. An accepted order waits in **Preparing** until someone taps **Start preparing**; you can also go straight to **Order ready**. A collected order stays 20 minutes, then moves to **Ended** under the board with the cancelled, rejected and expired orders. **Dismiss** hides one from this screen.
- On a narrow screen the columns are stacked; tap a column's name to open or close it.
- **Accept.** A new order has a big **Accept, ready in 20 min** button (the minutes come from the order or your shop's preparation time). One tap accepts it. **Change time** opens 15, 20, 30 and 45 minutes, and **5 minutes less** / **5 minutes more** with an accept button showing the chosen time. On an accepted order, **Change time** sends the new preparation time to the platform.
- **Reject.** **Reject** opens four reasons: **Too busy**, **Item unavailable**, **Closing early** and **Other**. Tapping a reason rejects the order at once: it is sent to the platform and cannot be undone. **Back** closes the reasons without rejecting.
- **Countdown.** A new order shows how long is left to accept it, from the platform's deadline. The time comes from the cloud, so a wrong clock on this till does not change it. Under a minute it says **Less than a minute left**. At the end it says **Time is up**: you can still try **Accept**, and if the platform says no the order shows **The platform no longer accepts this order**. An order with no deadline says **Accept as soon as you can**.
- **Ready and handed over.** **Order ready** moves the order to **Ready**, where the pickup code the courier or customer quotes is shown large. **Handed over** marks it collected.
- **Sending.** After a tap the order shows **Sending…** until the platform has it. If that takes more than a minute it says **The platform is not answering**: contact the platform through its own app. If the platform refuses, the order says **Not accepted by the platform** with **Try again**.
- **Scheduled orders** show **Starts at** and their start time; **Start preparing** appears when it is due.

### The alert at the top of every screen

When a delivery order waits for an answer, a strip appears at the top of every till screen, including the sale screen: **New delivery order** (or how many are waiting), the platform and order number of the one closest to its deadline, the countdown, **Has note** if the customer left a note, and **Open**, which takes you to that order on the board. It never covers the screen and never stops a sale. The note itself is never shown in the strip. On a phone the strip is a short block under the top bar: the title and countdown, then the platform, order number and **Open**; **Mute** and **Tap to turn on sound** sit on a small row under it.

- The till chimes when a new order arrives and again every 20 seconds while one waits (every 8 seconds under a minute). **Mute** silences it until the next new order. **Sound for new orders** on the board turns the chime off or on for this till (managers). If the screen has not been touched since it started, the browser may block sound: tap **Tap to turn on sound**.
- If this till has not heard from the cloud for about 10 minutes, the strip says **Delivery orders may not reach this till** with when it last heard, even when no order waits, and the board says the till is offline. Orders cannot arrive and your answers wait until it reconnects; the platform can still expire an order meanwhile, so check the platform's own app.
- On an additional till the board and strip are view-only and say **Answer delivery orders on the main till**.

### Customer notes

- A note from the customer is shown in a red box above the items, before anything else, so it is read first. Item notes are shown under their item. A new order with a note also says **Never accepted automatically: a person must read this note.** The till never guesses what a note means: read every note yourself, it can be an allergy.
- The customer's note may contain personal and health information, so this till erases it for you: it is blanked 24 hours after the order is finished (this till's own setting can make that 1 to 72 hours, never more; the note retention set in my.universaltill.com does not change the till's), or, for an order that never finishes, 14 days after it arrived (a scheduled order: 72 hours after its start time). The till does this on its own clock, also when it starts up, so a till that was switched off clears the note when it is next switched on. The board then says **Note deleted after 24 h, as this till's note retention is set** (with your setting). The order, its items and totals stay; only the note goes. An order still open is never blanked early. An order also counts as finished when the platform ended it because nobody accepted it in time, or when it was collected and then partly refunded. Backups the till makes leave every customer note out. A restore blanks every note in the backup it restores and in the copy of the current data it sets aside; backups made before this version can still hold notes until they are deleted on their usual schedule. When the till blanks a note it overwrites the note's bytes in its database, but parts of the database freed before this version, and storage the device has not yet reused, are not rewritten, so do not promise a customer that every trace is gone.
- If the customer's data is erased while an order is still open, the order is closed first and says **Order withdrawn**, then the note is erased.

### Kitchen ticket

When an order is accepted, the kitchen ticket prints by itself: **Delivery** or **Collection**, the platform, the order number, the time, each item with its options, and the customer's note in a box. It has no prices. If the platform has to confirm the accept first, the order says **Sending…** until it does, and the ticket prints once it is confirmed; if the platform does not confirm, the order says **Needs attention** and no ticket prints. A scheduled order prints at its start time, also when the till is offline. If the platform did not send its name, the till shows **Delivery platform**. Each order prints once; if the printer fails, the order goes on as normal, says **Kitchen ticket not printed**, and you can use **Reprint kitchen ticket**.

### Kitchen display

Accepted delivery orders also appear on every kitchen display, above the till's own orders, with the note and items and the **Start preparing** and **Order ready** buttons. New orders never reach the kitchen screen: accepting is done at the front.

### Other cases

- If the platform cancels an order after you accepted it, the order says **The platform cancelled this after you accepted. Stop preparing unless told otherwise.** (and, on the order's own page, **Cancelled after cooking started**).
- If an item on a delivery order is not in your catalogue, this till rejects the order for you and says so on the order, and your stock is not changed.
- Delivery orders are not till sales and take nothing from the drawer. The fulfilment buttons above are for web shop orders; delivery orders are answered on the delivery board.

## Orders from your website

If your shop has a website with a menu from Universal Till and orders on the website are available for your shop, **Online orders** also shows a **Website** tab on the main till. Customers order on your website, pick the order up and pay at the counter. Nothing is paid online.

1. **Turn it on.** Open the **Website** tab and tap **Take orders on the website** (managers). It is off until you do this. Your website needs an address and a phone number, because customers must know who they order from and must be able to ask about allergens. Somebody must be at this till during opening hours to answer orders.
2. **Answer an order.** A new order shows in the strip at the top of every screen and under **New**, with the items, the total and a countdown of about nine minutes. Tap **Accept, ready in 20 min**, or **Change time** to choose 15, 20, 30 or 45 minutes. The customer then sees the order number and the time. If nobody answers in time, the customer is told that the order was not accepted.
3. **Reject an order.** Tap **Reject** and choose **Too busy**, **Sold out**, **Closing soon** or **Other**. The customer sees it at once.
4. **Prepare it.** The kitchen ticket prints when you accept. The order moves to **To hand over**. Tap **Order ready** when it is ready: the customer's page changes too.
5. **Take payment.** The order is in **Open orders** under its number, like every order that is paid at the counter. Open it there and take payment as usual. If the customer never comes, delete it there.

- **Prices.** This till checks every order against its own prices. If something costs more than the customer saw, or is not sold any more, the till rejects the order by itself and the customer is asked to order again. Items that need an age check cannot be ordered on the website.
- **Pause.** **Pause** stops new orders for 15, 30 or 60 minutes, or until you tap **Resume**. Your website says that you are not taking orders. Connected delivery platforms are paused too.
- **Sold out.** Under **Mark an item as sold out**, find the item and tap **Sold out today**. It cannot be ordered online until 4 o'clock the next morning, or until you tap **Back on sale**. You can still sell it at the till.
- **Offline.** If this till has no internet, website orders do not arrive and the customer is told after about ten minutes that the order was not accepted. If you accepted an order just before the connection dropped, it says **The customer has not been told yet** until the till is online again.
- Pausing and sold out need permission to manage stock. Everyone signed in can answer orders.

## Notes

- These orders are **not till sales**. They are not in the drawer, the Z report, the Journal or the fiscal journal; the shop took and was paid for them online. To see totals per channel for a period, open the Online channels tab in Reports on the main till.
- Discounts, discount codes, automatic discounts and sales or campaigns that you set up in your online shop are not copied to the till, and promotions you set up on the till are not sent to the online shop. Each order brings only the discount the customer actually got: on each line, plus any order discount that could not be put on a line. The total is what the customer paid.
- Only the main till records online orders and takes actions on them. People who may see Reports can open this page; taking actions also needs permission to manage stock. On an additional till the page is view-only.
- If the till is offline, orders wait in the cloud and are recorded the next time it connects, and the actions you take wait on the till and are sent when it reconnects. Selling at the till is never held up by this.
- If this till stops being the main till, actions that were not sent yet stay on the page with a notice until you dismiss them. They are never thrown away silently.
