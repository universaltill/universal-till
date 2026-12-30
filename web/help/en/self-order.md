---
id: self-order
title: Self-order
section: Everyday selling
order: 40
public: true
summary: A customer-facing kiosk where shoppers browse by category, build their own order and pay at the kiosk or at the counter.
routes: [/self-order, /self-order/shop, /self-order/language]
keywords: [self order, self-order, kiosk, self service, customer, device profile, idle reset, pay at counter, place order, order number, exit kiosk, kiosk payment mode, table QR, language, customers order by themselves]
---

# Self-order

Self-order turns a till into a customer-facing kiosk: shoppers browse your items, build their own order and either pay at the kiosk or send the order to the counter. The screen is for customers, so it has no "?" link back to this manual. Find this topic through the manual's search, or from the help link on the **Kiosk payment mode** card in Settings.

## Which shops it suits

Self-order fits counter-service cafés, bakeries and quick-service shops, where a customer orders at a screen and collects at the counter. Guests ordering from their own phone at a table do not use these screens: the table QR opens a cloud page instead; see [Tables & floor plan](/help/tables).

## Set up a kiosk

1. Open Settings → **Look & feel** → **Display** → **Device profile** and choose **Self-order kiosk**. Only a manager can change it, and choosing it signs that screen out. The till stays a kiosk after a restart.
   - Alternative: give the **Self-order kiosk** user a PIN on the Users page and sign in with it. An additional joined till refuses that PIN. Use **Device profile** there instead: it asks you to confirm that the till becomes a satellite, and needs the main till to be reachable; see [Multiple tills](/help/multitill). (A coming change, off by default, lets any till be a kiosk without changing its role; see the same page.)
2. Open Settings → **Tills & devices** → **Kiosk** and, under **Kiosk payment mode**, choose **Card / contactless (kiosk)** (the default) or **Pay at counter**. It needs a manager. On a joined till this is a shop-wide setting.
3. In the same **Kiosk** section, under **Kiosk idle reset**, pick **Off**, 30, **60** (the default), 120 or 180 **seconds**. On a joined till this is a shop-wide setting.
4. Set the screen size (the 70% to 130% picker at the top of the card) and **Window mode** in Settings → **Look & feel** → **Display**. The window mode **Kiosk** (a locked full-screen window) is a different thing from the **Self-order kiosk** device profile: the profile decides what the till shows, the window mode decides how the window behaves. See [Languages & display](/help/display).
5. To offer more languages, install a language pack under Settings → **Language**. Picking a downloaded language there also makes it the till's own language, so set the till's language back afterwards. Installed languages appear on the start screen. Where the shop's own language has a regional version installed, only the shop's one is shown for that language.
6. Card payments need a payment method and a terminal; see [Payments](/help/payments). For receipts see [Printing](/help/printing).

## What the customer sees

1. **Start screen.** The shop name once the shop is named (until then no name is shown), "**Welcome!**" and **Tap to start**. When more than one language is installed, the languages are listed by their own names (English, Deutsch, Türkçe, العربية…), with no flags. With more than four languages installed the start screen shows the likely ones as large buttons side by side (the language of the shop's country from Settings → Currency/shop details, the shop's own language and English) and a **More languages** button that opens the full list in the page, with no pop-up. With no country set it shows the shop's language and English.

2. **Language.** A customer who taps a language starts their order in it: buttons, headings and totals follow, and Arabic and Farsi read right to left. Item names still show in your own words. The order is saved in the shop's language, so the kitchen ticket, journal and reports don't change. The receipt the customer takes away prints in their language, whether it prints by itself at the kiosk or a cashier taps Print after taking payment for a pay-at-counter order, unless your receipt printer can't print that language's letters; then it prints in the shop's language. A reprint from the journal is the shop's copy. When the order ends or the kiosk resets, the start screen is back in the shop's language.
3. **Dine in or takeaway.** The first question after the start screen is "**Dine in or takeaway?**". It is not asked if your shop doesn't ask dine in or takeaway. The answer is recorded on the receipt, journal and kitchen ticket, and changes the tax only if a tax plugin for your region uses it. The customer sees it again before paying and can change it there.
4. **Browse.** Buttons along the top show **All** and one button per category, with the category's picture or icon if it has one. There is no search box on this screen, by design. Tap an item to add it. With a barcode reader connected, a scan adds the item, or opens its options if it has any; a scan on the start screen starts the order. An unknown barcode says "We don't know this barcode. Please choose the item on the screen or ask our staff."

   ![The self-order shop screen with two items in the cart](img/self-order-shop.png)

5. **Options.** An item with variants or modifiers opens a picker. A variant choice is headed "**Choose a variant**"; a modifier group shows its own name. A * marks a required choice. The buttons are **Cancel** and **Add to cart**.

   ![The options picker open on an item with pack sizes](img/self-order-options.png)

6. **Your order.** The order sits in a bar at the bottom with the number of items and the total. Tap it and the list slides up: each line has − and + for the quantity and ✕ to remove it, and shows the item's photo or icon. Below are **Subtotal**, **Service Charge** (only when you set one, or a plugin adds a levy), **Tax** and **Total**. The total is exactly what is charged, the same as a sale at the till.
7. **Pay at the kiosk.** Tap **Checkout** and the kiosk shows "**Choose a payment method**". Only card payments through a connected card machine are offered. If no card machine is ready, the customer places the order and pays at the counter. Cash, gift cards and vouchers are for the counter. Tap **Cancel** or a method. While the card machine waits for the customer, the window shows "**Waiting for the card machine. Please pay there. To stop, cancel on the card machine.**" and has no **Cancel** button of its own, and the kiosk does not reset. If the kiosk gets no answer, it says it could not confirm the payment and sends the customer to the cashier: look for the sale in the **Journal** before you charge them again.

   ![The kiosk's payment method picker](img/self-order-checkout.png)

8. **Confirmation.** "**Order placed!**" with the **Order number**, a plain number such as 12. **Print receipt** prints one copy. A line counts down until the screen closes, after about 20 seconds, and **Next customer** closes it at once. If the receipt printer reports that it has no paper, the screen says so, asks the customer to remember the number or take a photo, and stays open for 90 seconds. Not every printer can report this. If order tracking is switched on for your shop, the page also shows a QR code the customer scans to follow the order; see [Customer order tracking](/help/customer-order-tracking).
9. **Left alone.** After the idle reset time with no touch (it does not count while a payment is open), the kiosk goes back to the start screen, the basket is cleared and the language returns to the shop's.

## Pay at the counter

With **Pay at counter**, the cart button reads **Place order**, and the dialog "**Pay at the counter**" shows the total and a **Place order** button. The kiosk takes no payment. It shows the customer an order number such as C-12, and the order waits in **Open orders** until a cashier brings it up and takes payment. It becomes a normal sale then. The kitchen ticket prints at payment for walk-up orders. See [Open orders](/help/open-orders).

![The pay-at-the-counter dialog](img/self-order-counter.png)

## Getting out of kiosk mode (staff)

On an Android tablet the screen is pinned only after setup is finished and a manager has a PIN, and Android asks once each time the kiosk starts. If you answer "No thanks", a red banner appears; tap it to be asked again. After the screen is pinned, a short message repeats how to leave.

If 🔒 cannot be reached (for example on an error page), touch and hold the top-right corner of the screen for 3 seconds to open the sign-in screen.

1. Tap 🔒. It is on the start screen, the shop screen and inside every kiosk dialog. Enter a manager's PIN. Give the **Self-order kiosk** user's PIN only to people who may turn a till into a kiosk: anyone who knows it can do that, and only a manager can turn it back.
2. A manager's PIN puts the till back to Register and opens the sale screen. Any other PIN (a cashier's, for example) is refused with "Only a manager can take this till out of kiosk mode": the till stays a kiosk and nobody is signed in.
3. On a satellite, a manager's PIN opens Settings and the kiosk stays (tap 🔒 to hand it back to customers). Other PINs are refused with a message saying the till is a satellite. (With the coming change that is off by default, a satellite behaves like step 2; see [Multiple tills](/help/multitill).)
4. In a locked full-screen window, use "**Locked out? Return to desktop**" on the sign-in screen, or **Exit to OS window** in Display settings. See [Users, PINs & shifts](/help/users) and [Languages & display](/help/display).

## What can go wrong

Each line is the message the customer sees, what causes it and what to do.

- "No payment methods are available right now — please pay at the counter." No card machine is connected, or its payment method is not active. Set one up under [Payments](/help/payments), or switch to **Pay at counter**.
- "Payment was declined — please try again or choose another method." The terminal or provider declined the payment. The customer retries or picks another method.
- "Something went wrong completing your order — please try again." The order could not be finished. Retry; if it repeats, ask the customer to order at the counter.
- The age-restricted message ("This order includes an age-restricted item. Please pay at the counter…"). The kiosk cannot check ID, so staff take that order. See [Age-restricted sales](/help/age-restricted-sales).
- "Some items can't be ordered here right now — please pay at the counter." The tax plugin for your region is unavailable. Staff take the order at the till.
- "Ordering here is unavailable right now — please order at the counter.", "Sorry, this order can't be completed right now. Please see the counter." and "Payment couldn't be confirmed — please pay at the counter." These come from the fiscal setup. Check the fiscal device or plugin and take the order at the counter.
- "No items found." The catalogue or the chosen category is empty. Gift vouchers are never listed on the kiosk, and inactive items don't show.
- A receipt in the shop's language instead of the customer's: your receipt printer can't print that language's letters.
- The kiosk resets while someone is still ordering: the idle reset time is too short. Raise it under **Kiosk idle reset** in Settings → Tills & devices → Kiosk.
- A double tap or rapid repeats at checkout are refused on purpose, so one order is never placed twice.
- "Your order is being placed. Wait for it to finish, then add more." The customer tried to change the basket (add or customize an item, change a quantity, switch **Dine in** / **Takeaway** or tap **Remove**) while the order was still being placed or paid. The basket can't change during checkout, so nothing is added to the order unseen or lost. Once checkout finishes or fails, the customer can start a new order or carry on with the basket.
- No network: the sale still completes. **Pay at counter** needs no network at all; card payment at the kiosk depends on your payment terminal.
