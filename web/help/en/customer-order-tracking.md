---
id: customer-order-tracking
title: Customer order tracking (QR)
section: Everyday selling
order: 46
public: true
summary: "Customers scan a QR code, on the self-order kiosk's confirmation or on the receipt of a sale rung up at the till, to follow their order's status on their own phone. Part of the Shop, Pro and Multi-location plans."
routes: []
keywords: [tracking, QR, customer, order status, self order, phone, receipt, counter]
---

# Customer order tracking (QR)

**Your shop has this only when Universal Till has switched order tracking on for it.** Until then no QR code is shown or printed, also on a plan that includes order tracking, and orders and sales work as usual. The rest of this topic describes order tracking once it is on.

Customers scan a QR code to follow their order's status on their own phone: after ordering at the self-order kiosk (whether they paid there or will pay at the counter), or from the receipt of a sale your staff ring up at the till. Like the self-order screen itself, the page the customer sees is customer-facing, so it doesn't carry a "?" link back to this manual — find this topic from the manual's search or topic list.

## How it works

1. When a customer completes an order at the self-order kiosk, the confirmation screen shows a QR code next to the order number (the confirmation stays up for about 20 seconds, long enough to scan).
2. When your staff ring up a sale at the till, the receipt carries a QR code with the line **Scan to track your order**: on the printed receipt and on the receipt shown on screen after payment. Reprinting the receipt prints the same QR, as long as the page still shows the order. This depends on the receipt setting described in the notes below.
3. Scanning it opens a small page of our cloud on the customer's phone, over mobile data or any Wi-Fi, showing the order number, large, and its current status — the same statuses your staff set on the **Orders** screen: preparing, ready, collected.
4. The page updates itself. The till reports a change at once, so a new order or a tap on **Ready** usually shows within 10 seconds. With a poor internet connection it can take 2 minutes or longer. A page opened before that says so and keeps checking.
5. The link opens in the language the kiosk was being used in. The receipt's link, printed or shown on screen after payment, opens in the shop's language.
6. If the customer chose to pay at the counter, the page shows **Waiting for payment at the counter** until your staff take payment for the order. From then on it shows the order's status like any other order. An order left unpaid for more than about 2 hours stops showing on the page until it is paid.

## What the customer can and can't see

- The page shows **only the order number and its status** — no names, no items, no prices, no payment details. The link is a long random code that can't be guessed, and each one belongs to a single order.
- If you refund an order in full, or void the sale, the page shows it as cancelled. If your staff set a status after a full refund (a goodwill refund with the food still coming), the page shows that status. Once the order is collected (or cancelled), the link keeps working for about 2 hours and then stops answering — an old receipt's QR doesn't stay live forever.

## Notes

- Order tracking is part of the Shop, Pro and Multi-location plans. On the free Local plan, on Local Plus, or while paid features are paused (the subscription ended, or the till couldn't confirm it with the cloud for more than 7 days), the confirmation and receipts show without a QR; the order or sale itself is never affected.
- The QR needs a till that is linked to our cloud and online. While the till is offline, the page keeps showing the last status it was told. The till's own network address never appears on a QR code or a receipt.
- Every till of the shop can show the QR: the main till, an additional till and a self-order kiosk. An additional till passes its orders on to the main till, which reports them, so the main till must be switched on. After an update, an additional till can take a few hours to start showing the QR.
- The **Order tracking QR (Shop plan and up)** box in the [Receipt designer](/help/designer) turns the QR on till receipts on or off. Until you first save the receipt designer, it is on, unless your shop doesn't ask "dine in or takeaway" (retail and service shops start with that question switched off), in which case it is off. Saving the designer keeps the box as it is shown. Receipts of refunds and voided sales never carry a QR. The box is greyed out on a till without the plan or without a link to our cloud, and while order tracking is not switched on for your shop.
- An order nobody tracks on the **Orders** screen (the usual case for an everyday sale at the till) stops answering 12 hours after the sale. Once your staff set its status, the rules above apply instead. An open order whose status has not changed for two weeks stops showing.
- If the receipt designer says that our cloud has another till recorded as your shop's main till, receipts on this till carry no tracking QR: the cloud takes the order list only from the till it has recorded as the main till, for example while an old, replaced till is still recorded. Contact support if you don't know which till that is. The QR comes back by itself once this till's list gets through. Its additional tills and self-order kiosks stop showing the QR too, within a few hours, and start again with it.
