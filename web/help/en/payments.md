---
id: payments
title: Payments
section: Everyday selling
order: 20
public: true
summary: Cash is built in; card and other payment methods come as plugins from the store — for example a card provider with a card reader (terminal) or QR-code payment.
keywords: [own terminal, external terminal, cash, card, card reader, which reader, tender, change, split, preferred method, provider fee, refund, plugin, card plugin, qr pay, give money back, money back, refund a customer, return an item, broken item, card machine, card machine not working, take card payments, pay by card, half cash half card, wrong amount, charged too much]
---

# Payments

Cash is built in; card and other payment methods come as plugins from the store — for example a card provider with a card reader (terminal) or QR-code payment.

## How to use it

1. Install a payment plugin from the store (Plugins → Store) and enter your account keys in its settings — card providers with a card reader (terminal), QR-code payment providers and others all install and configure the same way. A demo payment plugin is also available from the store for trying the payment panel out before a real provider is connected.
2. If you use a card reader, add it under **Settings → Payments → Card readers** ([Card readers](/help/card-readers)). The payment plugin's own settings have no reader field.
3. At checkout, tap **Pay** (it shows the total) to open the payment panel (the basket stays visible while it's open) — the preferred method leads and each button can show an estimated fee (set the preferred method and its fees in **Configuring payment methods** below) — pick the cheaper one; a declined card leaves the basket untouched. The preferred method is the panel's first button and spans its whole width, so **Pay** then that button charges the exact amount owed in two taps.
4. On a card reader the customer has about 18 seconds to tap or insert. After that the till tells the reader to stop and shows **Payment declined**, so a card offered too late is refused. If the card was already being read when time ran out, the payment still goes through and the sale shows as paid. After a card decline that came after a wait, tap **Pay** again on the **same basket** first: the till checks the earlier attempt and, if it went through, completes the sale with it instead of charging again. If it is declined again straight away, the earlier attempt is still being checked — wait a minute and tap **Pay** again. If you change the basket or pick another method instead, check the reader's screen or your provider's dashboard before charging again.
   If this till cannot record a card payment safely, it will not take it. After a restart it returns any card payment that never became a sale. A card tap that was already charged, and any payment it could not settle, are listed instead under **Settings → Payments → Payments needing attention** (and in the till's log) for a manager to deal with at the payment provider.
5. These quick buttons under the panel's **Pay** tab always charge the *exact* amount owed in that one method. When a customer pays cash and needs change, use **Cash given…** (see "Giving change on a cash sale" below). To pay with more than one method, use **Split**.

## Tips at checkout

A tip row sits above the payment buttons when tips are switched on. It is on by default for **service** shops (salons, barbers) and off for other shops until a manager turns it on (**Settings → Payments → Offer a tip at checkout**).

1. Before tapping a payment method, choose the tip: **No tip** (already selected, so declining costs nothing), a percentage button (each shows the amount it adds), or **Other amount** to type one. The line under the buttons shows **Total with tip**.
2. Tap the payment method as usual. The tip is added to the amount charged and kept separately, so it is not counted as sales. A cash tip is not counted as cash sales either: the end-of-day report shows it on its own **Tips held out** line. The cash itself stays in the drawer until you pay it out, so the drawer count still expects it.
3. On the **Split** tab each payment has its own **Tip amount** box. The **Amount** you enter is what is handed over, tip included; **Fill remaining** adds the tip you typed.
4. A tip cannot be more than the bill; on a split sale that is the tips of all payments together.

Set the percentages under **Settings → Payments → Tip percentages**: up to five, separated by commas, decimals allowed (`10,15,20` or `12.5`). Percentages round to the nearest minor unit, halves up. The tip is for the staff member by default; a country setup may make it the business's. The **Tips** tab of Reports lists the tips taken and lets a manager record who was paid.

## Card on your own terminal

If a manager has added **your own terminal** (see [Card readers](/help/card-readers)), it works without a plugin and without internet:

1. Tap **Pay**, then **Card** (or **Card reader**), and pick your terminal under **Which reader?**.
2. Type the amount shown into your terminal and let the customer pay.
3. Tap **Paid** if it was approved. You can first enter the **Auth code** and the **Last 4 card digits** from the terminal's slip; both are optional. Tap **Declined** if it was refused: nothing is recorded and the basket stays as it was.

The till cannot check this payment: it records what you tell it. Each one is kept in the audit log, and it has its own line, **Card (own terminal)**, on the X and Z reports. Never type a full card number.

## Cancel a card payment that is waiting

While the till waits for the customer to pay on a card machine, a panel shows **Waiting for the customer's card** with a **Cancel** button. With some card providers it also says whether the payment has reached the card machine; if it has not, check that the machine is on and connected. **Cancel** only asks the card machine to stop; the till then shows what the machine reports:

- Stopped: the till says **Payment cancelled on the card machine. Nothing was charged.** and the sale stays open.
- The customer had already paid: the payment goes through and the sale completes. Cancel never undoes a payment.
- The machine does not answer: the till says it does not know whether the customer was charged and keeps the sale locked on that payment until it is settled (see [Card readers](/help/card-readers)). Never take the payment again before you have checked.

The till waits as long as the card machine is still busy with the customer (a tip screen, a PIN, finding the card), for a limited time: 30 seconds for most card providers, and 2, 3 or 4 minutes for card machines that ask for a tip or a PIN first (see "How long the card machine waits" below). What it shows next is what the machine reported:

- Cancelled on the machine by the customer or by you: **Payment cancelled on the card machine. Nothing was charged.**
- The card was refused: **Card declined. Nothing was charged.** The till never shows why a card was refused.
- Nobody finished in time: the till asks the machine to stop and says **The card machine waited too long and stopped the payment. Nothing was charged.** Tap **Pay** to try again.
- The machine reported another failure: **The payment did not go through on the card machine.** Try again or use another payment method.

A card machine whose plugin cannot be stopped from the till shows **This card machine cannot be stopped from the till**; cancel on the card machine itself.

## The button Card (other device)

The plain **Card** button records a sale as paid. It does not ask any terminal. When a card terminal is connected to the till, this button is called **Card (other device)** on staff payment screens and in **Settings → Payments**: it is for a card machine that is not connected to the till. Customers cannot choose it on the self-order kiosk while a terminal is connected. Receipts, reports and the journal still say **Card**. On a till without a connected terminal the button is called **Card** and always shows.

Type the amount into the other card machine and let the customer pay there, then tap **Card (other device)**. For the connected terminal use its own button: a wrong tap on **Card (other device)** means that the goods leave the shop and nobody has paid.

If you do not need the button, a manager can hide it: open **Settings → Payments** and remove the tick from **Show the button Card (other device) beside a connected card terminal**.

If the button is hidden and the connected terminal is broken:

1. Type the amount yourself into a terminal that works, and let the customer pay there.
2. On the till, tap **Pay**, then **Card by hand**.
3. The till asks: **Has the customer paid … on the terminal?** If the terminal's receipt shows that the payment went through, a manager enters their PIN and taps **Confirm**. If not, tap **Cancel**: nothing is recorded.

This counts for one sale. In the journal the payment is marked **Card payment entered by hand, confirmed by a manager**. If an earlier card payment for the same sale is not clear yet, settle that one first.

## How long the card machine waits

A manager chooses how long the customer has to pay on the card machine: **Settings → Payments → Wait for the customer on the card machine**, then **2 minutes**, **3 minutes** or **4 minutes**, then **Apply**. Until you choose, it is 4 minutes.

- The time is for the customer: the tip screen, the PIN and finding the card. When it is over, the till asks the card machine to stop and waits a little longer for its answer, so the message can come up to 45 seconds after the chosen time.
- It applies only to card machines that wait for the customer. Card providers that answer within 30 seconds, tap to pay on a phone and your own terminal are not changed.
- **3 and 4 minutes need a current card machine plugin: version 0.4.3 or later.** An older one stops waiting after about 2 minutes, whatever you choose here. Update your card machine plugin under **Plugins** (see "Install, set up and update a card plugin" below).
- The till does not lock itself while a payment is waiting. The auto-lock starts counting again when the payment ends.
- The setting is for the whole shop. On a joined till it is saved through the main till, and it applies from the next card payment; a payment that is already waiting keeps the time it started with.
- Choose a shorter time if a forgotten payment should free the till sooner. You can always stop a waiting payment yourself with **Cancel**.

## Install, set up and update a card plugin

Card payments are plugins from the Plugin Store, one per card provider. A manager installs them on the **main till** (**Plugins** → **Store**, open the plugin, accept the terms if asked, **Download**, then **Install**); joined tills receive them within about half a minute. The steps are the same in the Windows and Android store apps as in the direct download. Selling is never affected by any of this.

Then open the plugin's **Settings** on the **Plugins** page. Each field shows its name and a short help line (support may ask for a field's setting key, for example `api_key`; it shows when you point at the field name). Keys you paste there are secret: the till shows them hidden, and they stay on this shop's tills.

Each card plugin's fields come with their own help line. In general:
- **Account key** — your own key from your card provider's dashboard. Most providers have test keys: nothing real is charged with one. A live key charges real cards.
- **Card reader** — add the reader for each till that has one under **Settings → Payments → Card readers** ([Card readers](/help/card-readers)); a payment plugin's own settings have no reader field. With no reader a card payment is declined.
- A wrong or revoked key declines every payment and refund; the till's log file names the reason `invalid_secret_key` (see [Where the till's log is](/help/recovery)). The cashier sees only the general **Payment declined** message, so check the key in the settings if every card is declined.
- A plugin's test or training mode never charges a card; use it for training only and never for real sales.

A plugin added with **Import from file** starts with none of its permissions granted, and its payments are declined until a manager grants them on its settings page; a store install grants them for you.

Try it before real customers: install the plugin with a test key or in your provider's sandbox, then take a small test payment and a test refund from the basket.

### Rename a card button

You can change the text on the card buttons in the Payment screen. This changes only the button. Receipts, reports and exports keep the normal name.

1. Open **Plugins** and open the plugin's settings.
2. Fill in **Tap to Pay button name** or **Card reader button name**. Plugins that offer this say so in their setting.
3. Select **Save**. The new name shows once the sale screen is opened again (or reloaded); a sale screen that is already open keeps the old name until then.

Use one line, up to 24 characters. Leave the field empty to go back to the standard name ("Tap to Pay on phone" or the card plugin's own button name). Only people with permission to change settings can do this.

On an iPhone the Tap to Pay button always keeps Apple's name, "Tap to Pay on iPhone", and cannot be renamed. On the card reader app only the card button is shown.

**Updating.** Payment plugins are not updated for you. A green **Plugin updates available** chip appears in the status bar when a newer version exists; open **Plugins**, update it on the main till, and try one small payment afterwards. If something goes wrong, **Versions** on the plugin's card rolls back to the earlier version (see [Plugins](/help/plugins)).

**Refunds.** A card refund goes back through the same provider. With a bill split over several card payments, the refund screen asks which payment the refund goes back to. Some providers list a refund as a separate entry in their dashboard, with the original payment still shown as paid there.

## Card keys kept in the cloud

On a paid shop, the card provider key you save in my. is kept in the cloud, encrypted for your shop only. A till that has the plugin installed fetches the key by itself: when it starts, after it has checked in, and after a payment was declined because the key was missing. The sale in front of you never waits for it; try the payment again a minute later.

A key you type on a till under **Plugins → settings** is saved to the cloud as well. Under the key field a small label tells you where things stand:

- **Key received from the cloud:** this till has the key.
- **Key up to date:** nothing newer exists.
- **No key saved in the cloud:** save one in my. or type it on this till.
- **Key removed in the cloud:** the key was removed and has been cleared here too.
- **Key saved to the cloud:** the key typed on this till is now in the cloud.
- **The cloud has a newer key:** the cloud copy wins; the key typed here is kept until the till fetches the newer one.
- **Key not available, will retry:** the till could not reach the cloud. Cash and the rest of the sale are not affected.
- **Waiting for this till to register:** the till tells the cloud who it is at its next check-in.

Live card keys are never sent: only test keys are kept in the cloud. A free shop keeps its keys on its tills only.

## Configuring payment methods

Once at least one payment method exists on the till (cash, card, gift card and voucher are there out of the box; a payment plugin adds its own branded method alongside them), a **Payments** card appears on **Settings**:

- **Preferred method** — which method leads at checkout: for cash, card and any payment-plugin method, it's the first, full-width button in the payment panel. (Picking a gift-card or voucher method here doesn't do this — those never appear as one-tap buttons in that panel, only under **Split**.) Pick it, then **Apply**. Leaving it at "—" lists every method in its normal order instead — cash first on a till with no payment plugin installed.
- **Provider fees** — what each provider charges you, as a percent plus a fixed amount per transaction (e.g. `2.50` % + `0.10`; a comma works too — `2,50` % + `0,10`), and the percent takes at most two decimals (`2.75` is fine, `2.875` is refused). Both can be typed with Arabic or Persian digits too. The checkout panel uses these to show an estimated fee next to each method's button, so the cashier can steer a customer toward the cheaper one when it doesn't matter to them. Set a method's fee and **Save** it — a blank or zero fee is fine and just shows no estimate.

What can go wrong: a percent outside 0–100, or a negative fixed amount, is refused before it's saved — fix the number and try again.

Changing either setting needs a manager's or admin's role — the same [manager-approval prompt](/help/elevation) as other settings changes.

The owner can also change the preferred method, the tips and the fees in my.universaltill.com, under **Till settings → Payments at the till**, after signing in again. The main till applies the whole change or none of it the next time it is online.

## Choosing a card reader

When a till has more than one card reader set up (a manager adds them under **Settings → Payments → Card readers**, see [Card readers](/help/card-readers)), the payment panel shows one **Card** button instead of one button per provider. Under its name the till shows the reader used last, so you can see the default before you tap.

1. Tap **Pay**, then **Card**. The till checks the readers for a moment (never longer than a few seconds, and you can tap **Choose another method** at any time) and shows **Which reader?**.
2. The reader used last on this till is already selected. To use another one, tap it. Tapping a reader only selects it; nothing is charged yet.
3. Tap **Pay** on the selected reader. The reader then asks the customer for their card as usual.

Each reader shows what it is doing, in words and an icon: **Ready**, **Busy** (another payment is running on it), **Offline** (the till cannot reach it), **Needs setup** (ask a manager), or **Unknown** (the check did not answer; you can still try it). A reader that cannot be chosen stays in the list with the reason under its name. If only one reader is ready, the till uses it without asking, and says so. If none is ready, use another payment method or ask a manager.

Under each reader's name the list says whether it can take a payment without internet: today every card reader shows **Needs internet**, so when the till is offline take cash or another method instead.

On a split payment, each card part has its own **Reader** choice, so two parts can go to two different readers.

If a card payment could not be confirmed (see **When a card payment can't be confirmed** below), the retry is limited to the reader it was started on; the panel shows only that reader and says so. A card refund goes back through the provider and the reader the sale was paid on, and still works if that reader has since been removed or is switched off.

## Giving change on a cash sale

The **Cash** button pays the exact total in one tap. When the customer hands over more:

1. Tap **Cash given…** next to **Cash**. The step shows what is due, an **Exact** button and a few round amounts above it (for a 22.00 bill: 25.00, 30.00, 40.00, 50.00), each with the change it gives.
2. Tap the amount the customer handed over, or type it in **Other amount** and tap **Take cash**.
3. The sale completes. A big **Change to give** line above the receipt shows the change to hand back, and the receipt prints **Cash** (what was handed over) and **Change**.

The till always works the change out itself, on every way of paying: on the **Split** tab the **Change** box fills in as you type a cash amount above what is still due, and if it is left at `0` the till still records the change. Takings, the drawer count and the end-of-day report count only the sale total, never the change.

What can go wrong: too little cash is refused and nothing is recorded; take the rest another way. A card or other non-cash payment can never be more than what is still due: it is refused before the card is charged, because there is no change to give on a card.

## Splitting a payment across methods

Use this when one sale is paid for with more than one method — part card, part cash, a gift-card plugin topping up the rest, and so on.

1. Open the **Split** tab under the basket.
2. For the first portion: pick its method, type its amount (and change, and an optional reference — a card reader's transaction id, for instance), then **Add Payment**. It's added to a running list of pending payments, each shown with its net amount and a ✕ to remove it if you added it in error.
3. Repeat for each further portion. **Fill Remaining** does the arithmetic for you — it fills the Amount box with whatever the pending payments don't yet cover, so you don't have to work out the last portion by hand.
4. Once the pending payments cover the total, **Complete Sale**. (If you only ever need one payment, typing it into the form and pressing Complete Sale straight away works too — it's added for you first.)
5. **Clear** empties the whole pending list and starts over.

What can go wrong:

- **Complete Sale** with nothing entered and nothing pending is refused with a prompt to add a payment first.
- **Complete Sale** with the pending payments still short of the total is refused with a message that the amount received doesn't cover the sale total — add the rest (or use **Fill Remaining**) before trying again.
- **Fill Remaining** itself is refused if the pending payments already cover the total (there's nothing left to fill), or if the basket isn't in a state to accept a payment right now.
- The Amount and Change boxes here take a normal currency amount (e.g. `2.50`) — unlike the small per-line discount box on the basket itself, which takes the smallest currency unit (see **Selling & checkout**'s Discounts section) — so don't carry that habit over between the two.

## When a card payment can't be confirmed

Sometimes a card reader can't tell the till whether a payment went through. The till then shows **The card may have been charged. Tap Pay again to settle it. Do not take another payment. If it stays open, a manager must check it with your payment provider; New sale then clears this sale.** and keeps the sale on the screen.

- **Tap Pay again with the same payment.** The till asks the provider again, using the same request, so the customer is not charged twice. Any other payment (a different method, amount or reference) is refused until this one is settled. If the sale was split, it stays locked until every unclear payment in it is settled, even when another part is refused.
- **If the message says that the payment plugin gave the till no answer**, tapping Pay again cannot settle the payment, usually because the plugin is too old. Tap **New sale**, look at the payment in your payment provider's dashboard, and do not charge the card again before you have looked. Then a manager updates the payment plugin on the **Plugins** page. The payment stays under **Payments needing attention** until a manager settles it.
- **If you clear the sale instead** (**New sale**), park it, or open another order over it, the till sends back the card payments it already knows were taken for that sale, automatically. The payment it could not confirm is **not** sent back, because the customer may never have been charged. It goes to **Payments needing attention**, where a manager can settle it, also when the card provider cannot be reached or its plugin is switched off. If the card provider can cancel a payment, the till also asks it to cancel this one, but the card machine may still ask for the old amount. **Check the machine and cancel there before you start the next payment.** If the customer pays the old amount, a manager finds it under **Payments needing attention**. A red message tells you which case applies. **New sale** does not ask anything extra because a payment is unclear: it asks for a manager PIN only when the basket has priced items and you are not allowed to clear them yourself. The till keeps the amount, the method and the time of the unclear payment, but not the items of the basket. Note them if you need them to match the payment later.
- **What to do next:** check the payment with your payment provider, and refund it there if the customer was charged. Do not charge the customer again until you have checked.
- **Where to find the details:** a card payment the till could not send back, or could not settle after a restart, is listed under **Settings → Payments → Payments needing attention** (see below). Each payment (method, amount and request reference) is also listed under **Recent problems** on the Back office page. Your provider's dashboard shows the final state of each payment.

The message appears once. If you miss it, **Recent problems** is the record. Nothing here needs the internet to start: clearing or parking works offline, but the screen may take a moment to update while the till waits for the card provider to confirm each payment it sends back. If a payment was still being taken when you cleared or parked the sale, the till does not complete that sale and sends the payment back too. Once the till has started signing (where a fiscal signer is installed) or saving a paid sale, **Clear**, **Hold** and opening another order are refused for that moment with a "payment in progress" notice, so a sale that was paid is never parked or sent back; try again once the sale is done.

## When a card payment is declined

If the card provider refuses a payment, a red message appears at the top of the payment panel, just under the **Pay** and **Split** tabs. The sale stays open, the basket is kept, and **nothing was charged**. Choose another method or try again; the message clears on the next attempt, or tap **✕** to dismiss it.

- **Payment declined — try again or choose another method:** the card was refused. Try again or use another method.
- **No card reader is set up on this till:** this till has no card reader of its own (settings copied from the main till do not include its reader). Take the payment another way, or ask a manager to add a reader under **Settings → Payments → Card readers** (see **Choosing a card reader**).
- **The card reader is not connected:** check it is switched on and online, then try again.
- **The card reader is busy with another payment:** wait a moment and try again.
- **The card payment service refused this till's connection:** ask a manager to check the card payment settings for the plugin.

## If the connection drops while paying

If the screen loses the till's answer while a payment is being saved, it shows **Checking with the till…** in the Pay window, or above the sale screen if you close the window, while it asks the till again. If the customer is still paying on the card machine, it keeps checking until that payment ends, for up to 5 and a half minutes. Scanning and basket changes are held back until the check ends, so scan the item again afterwards. You can still lock the till or use the status bar.

- **The sale went through:** the screen shows its receipt with **This sale went through. The connection dropped before the receipt reached this screen.** Print, **New customer** and **Refund** work as after any sale; the receipt is not printed a second time.
- **This sale was not paid. Take payment again.** The till says this only when it is sure no sale was saved, no payment was started and no earlier payment on this basket is still unresolved; the basket is as it was. Closing and reopening the Pay window clears this line.
- **The till cannot tell if this sale was paid. Look for it in the Journal before you take payment again.** The till says this when it does not answer within about a minute, cannot tell, a payment was started, or an earlier payment on this basket is still unresolved. The line stays, also when you reopen the Pay window, until you tap ✕ or start a new payment. Look for the sale in the **Journal**, and in **Payments needing attention** for a card, before you charge the customer again.

The receipt can only be shown again for a few minutes, and only to the cashier who took the sale; you can always find it later in the **Journal**.

## Payments needing attention

While something waits here, a line at the top of every page says how many payments need a look, with a button to this list. Only people who may open the list see the line. It goes when the last payment is settled.

A manager sees this card under **Settings → Payments**. It lists card payments the till could not deal with by itself: a refund that **failed** (the customer may still be charged), a refund the provider **did not confirm** (**Please check**: the customer may already have been paid back, and the sale takes no other refund until you repeat the same refund or enter the provider's total here; another till of the shop does not know about it), a refund that was **marked as handled** in an earlier version without saying what happened, a payment the till could not confirm because it restarted (**Please check**), a card tap that **was charged** but whose sale was lost in a restart (**Charged, no sale**), and a card refund that **went back to the customer** but whose return the till could not record (**Refunded, no return recorded**). Cashiers do not see it, and it is hidden while nothing needs attention and no refund was decided in the last 90 days. Each row shows the amount, the payment method, the time and the end of the provider's reference, so you can find the payment in your provider's dashboard.

1. **Check the payment with your payment provider first.** Match it by amount, time and reference. The list can only tell you what the till knows.
2. **Refund failed:** if the provider shows the payment was **not** refunded, choose **Try refund again**. The till asks for a manager PIN and sends one more refund for the exact amount of the original payment. If it goes through, the row leaves the list. If it fails again, the row stays: refund it in your provider's dashboard instead. If the provider shows the payment **was** refunded already, do not try again: the customer would be refunded twice.
3. **Mark as handled** once the payment is refunded or confirmed at the provider (or was never charged). It asks for a manager PIN, sends nothing to the provider and takes the row off the list. You can add a short note, which is kept in the audit log with your name. A **Please check** payment that is not a card tap or a refund can only be marked as handled, unless its row has **Ask the provider** (next point): the till never sends a refund for it, because the money may already have moved. A refund never has this button: you say what happened instead (points 6 and 7).
   - **Ask the provider** appears when your card payment plugin can look a payment up. The till asks for a manager PIN and then asks the provider what happened. If the customer had paid, the till sends the money back, because there is no sale for it. If the customer already has the goods, choose **Mark as handled** instead. If nothing was charged, the row leaves the list. If the provider cannot say yet, nothing changes: try again later.
4. **A card tap that the till restarted in the middle of** (**Please check**) asks **What happened?** instead: choose **Not charged** or **Charged — refund at the provider**. The till asks for a manager PIN and then asks the payment service first. It refuses **Not charged** if the service says the payment went through, and it refuses **Charged — refund at the provider** if the service says nothing was charged. If the service cannot be reached or could not confirm the payment, pick a reason first (for example **The customer left without paying**); the choice is kept in the audit log with your name. After **Charged — refund at the provider**, refund the customer in your payment provider's dashboard: the till records no sale. Either answer takes the row off the list and lets card taps on that payment service start again; until then the till refuses new card taps on it, so a customer is never charged twice. A card tap you have already answered here is not listed again after the till restarts. Cash and other methods are never held up.
5. **Charged, no sale:** the till restarted after the customer's card tap was charged but before the sale was saved, so there is no sale. The till does not refund it and sends nothing to the payment service. Refund the customer in your payment provider's dashboard, then choose **Charged — refund at the provider** and enter a manager PIN (you can add a note). The row leaves the list and the audit log keeps your name. It cannot be recorded as not charged, because the payment went through. Card taps are not paused while it is listed. The same row also appears for a card tap whose payment was confirmed but whose sale was not saved when the till restarted. For that row, check the payment in your provider's dashboard first, and refund it only if it has not already been refunded.
6. **Refunded, no return recorded:** the payment provider sent the refund back to the customer, but the till could not save the return, so stock and totals do not show it. The row names the receipt that was refunded. **Do not refund it again.** Choose **Refunded** and enter a manager PIN: the till records the return now and sends nothing to the provider. While the row is listed, the refund screen of that receipt shows a red warning, "This sale was already refunded to the customer.", and the till refuses every other refund of it.
7. A refund that is **not confirmed**, or that was marked as handled in an earlier version, asks **How much does your payment provider show as refunded for this sale, in total?** Until you answer, the till refuses every other refund of that sale, also in cash; other sales are not affected. The refund screen of that sale lists what blocks it, with a button to this list. Sign in on **the same till**: another till does not know about it. A refund marked as handled in an earlier version is listed, and blocks its sale, for 90 days after that; then check the provider yourself before you refund that sale.
   - **Find the total.** Open your provider's dashboard and open the payment the field names: amount, payment method, provider, card ending, time and the end of the provider's reference. Add up every refund it shows for that payment, also those still pending, in the currency of the sale. Many dashboards show only single refunds: then add them up yourself. A sale with several payments at this provider has one field for each: fill in every field. If the sale was also paid with another provider or in cash, leave that out. If there is no refund, enter **0**. A payment that your provider **cancelled** counts as refunded in full, also if it shows 0 refunded: enter its whole amount. Type the amount with a comma or a point, without a thousands separator, and tap **Check**. The till does not show its own total first, so that nobody copies it.
   - **The till compares** your total with what it has recorded for this sale: all its returns on this payment provider, also from other tills, and the refunds closed as **Refunded, but not recorded here**. The manager PIN window repeats both totals and says what happens next. Read it before you enter the PIN.
   - **This refund is missing:** the till records the return (sales, reports, stock, receipt), once, and sends nothing to the provider. What is left of the sale can still be refunded.
   - **Nothing is missing**, or the difference fits another refund of this sale: this refund is closed without a return. When no other refund is open, the sale can be refunded again. A card refund may be refused for up to 10 minutes after that; then wait and try again. The till tells the card plugin, and an up-to-date plugin asks the provider before it sends money. **Cash is not checked:** if your total was too low and you pay cash, the customer is paid twice.
   - **Your provider shows less than this till has recorded:** nothing changes, and the sale stays closed. Check that you opened the right payment, and that you entered the whole amount if the payment was cancelled. Try again later: a refund can take time to appear. If it stays less, a refund recorded here was never paid. Pay it in your provider's dashboard, or ask your provider for help, then enter the new total.
   - **The totals do not answer it:** nothing changes, and the till says how much is unexplained. Look at each refund at your provider: its amount, its time, and if it belongs to this sale. With several payments, one that is not clear is enough. A refund made by hand in the dashboard is one possible reason.
   - **I cannot check now:** nothing changes, and the sale stays closed for refunds until somebody checks.
   - **Other tills were not checked** means that this till has no current contact with the shop's other tills, or that its copy of their sales is off or behind. Another till may have made a return that this till does not know. The till then records nothing until the contact is back, or until you have looked on the other tills and ticked the box. Also with contact, a return made there in the last minutes may not be here yet.
   - **On an additional till** a return may be known only from the copy of another till's sales. This till then cannot tell what is left of the sale, and refuses its other refunds until it becomes the main till: make them on the other till.
   - **Only a part was sent:** a refund split over several card payments can stop halfway. The row then says so. Send the rest in the provider's dashboard first, then enter the new total. If the rest cannot be sent, choose **Refunded, but not recorded here** and correct your stock and totals by hand. The till also offers this when it cannot record the return, for example because the sale has changed since. This till then refuses every other refund of that sale; make one in your provider's dashboard if you need it.
8. **Was an answer wrong?** Open **Refunds a manager decided** at the end of the card and enter the total again. Refunds that keep their sale closed come first. Each change asks for a manager PIN and is kept in the audit log. A return that is already recorded cannot be taken back, because it has its receipt and is in your reports. If the provider shows that the customer did not get that money, send the refund in the provider's dashboard: then your records are right.
9. **"Nothing was sent now"** on the refund screen means that the card plugin could not send the refund (for example a fault in its own records), or that it found, or could not rule out, an earlier refund this till does not know: one made in the provider's dashboard, on another till, or before a backup was restored. Do not give cash. A manager checks the payment in the provider's dashboard first.
10. On an **additional till** a card tap cannot be refunded here: refund it on the main till, then say here what happened.

The list, **Mark as handled**, comparing a refund total and recording a card tap with a reason work without the internet. Sending a refund needs the payment provider, as any refund does. None of this stops sales at the till.

## Signed, no sale

If your country uses a receipt-signing service (a TSE), the till asks it to sign each sale and refund before saving it. If the till then cannot save the sale (for example a storage error), the sale is refused and any card payment taken for it is reversed, but the signing service may already have signed it. For a card refund the provider has already sent the money back to the customer: the refund stays paid and is also listed under Payments needing attention. A manager sees such an entry under **Settings → Payments → Signed, no sale** (cashiers do not, and the card is hidden while nothing is listed). It is also named under **Recent problems** on the Back office page.

1. Write down the **sale number** shown on the row, and tell your tax adviser. The row also shows the signature counter and transaction number when the signing service gave them.
2. Choose **Mark as handled** and enter a manager PIN (you can add a note, which the audit log keeps with your name). This sends nothing to the signing service, signs nothing again and creates no sale: it only takes the entry off the list.
3. Do not ring the sale up again expecting the same signature. The till never signs a transaction twice.

The list and **Mark as handled** work without the internet. None of this stops sales at the till.

## When a Tap to Pay payment is not confirmed

A tap on a phone can leave the till unsure whether the customer was charged (a lost connection, or the bank still processing). The till then shows **Payment not confirmed** with the amount, locks every other payment, and keeps the sale on the screen. It never says "declined", because the card may have been charged.

- **Check again** asks the payment service. If it says the payment went through, the screen shows **Paid already**: tap **Continue** to finish the sale. If it says nothing was charged, the screen shows **Not paid**, the sale unlocks, and **Try again** starts a new payment. If it is still processing, wait a moment and check again; the till only asks once every two seconds.
- **Cancel this payment** asks the service first and only lets go of the sale when nothing was charged.
- **Ask a manager** opens a step for a manager. They type their PIN and see what the payment service says. If the service says the payment went through, they can only **Approve payment**. If it says nothing was charged, they can unlock the sale. If the service cannot be reached, they must pick a reason, and the choice is recorded with their name. If the amount charged is different from the sale, the screen shows both amounts and the manager can **Accept and record** it; refund any difference outside the till.
- If the payment could not even start, the till says **Could not start the payment. Nothing was charged.**, the sale stays unlocked, and you can try again or use another method.

## Gift vouchers

To sell a gift voucher, or take one the till issued as payment, use the **Split** tab too — see [Gift vouchers](/help/vouchers).

## Refunding a payment

Refunding the whole sale at once also pays back the tip, and the tip report goes down. Refunding only some items keeps the tip. Where a tax device signs your sales, a refund does not pay back the tip yet.

Refunds are started from the sale itself, not from this panel — open the original sale under Journal → sale history and choose **Refund**. The refund screen always offers cash, plus whichever other methods were actually used on that specific sale — so a split cash-and-card sale can be refunded into either, but the method list never grows an unrelated method the sale never used. See **[Selling & checkout](/help/sell)**'s refund step for the full walkthrough, including how a service charge is refunded proportionally. A card refund finds the original card payment from the sale itself, on any till, even if the card plugin was reinstalled since. If the card payment plugin sends its own slip text for the refund, it prints on the refund receipt — see [Printing](/help/printing). If a card sale was taken before the till recorded the provider's reference for it, the refund is declined and you refund that card payment in your card provider's dashboard instead. While a refund is being sent, the **Refund** button greys out and **Sending refund…** shows beside it, and if the same screen submits it again in that moment, it is refused with a message. Repeating the same refund from another tab or device is not stopped by the button, so check the receipt's returns before refunding again. While a card refund of a sale is not confirmed, the till refuses a different refund of that sale from any tab or device (another payment, amount or method, cash too); open the refund screen again and repeat the same refund. Opening the refund screen again while a refund of that sale is not confirmed fills in that refund (quantities, method and payment) and shows a note saying so; tap **Refund** unchanged to ask the payment provider again. If the till cannot fill it in (for example a refund started before this update), the note names the refund's amount and method so you can enter exactly that refund.

If the card provider refuses a refund and sends a slip for it, the till prints that slip once with the heading **REFUND NOT MADE**. It is not a receipt, no return is recorded, and no money was sent back.
