---
id: claim
title: Store registration & claiming
section: Connecting & extending
order: 320
public: false
summary: Registering connects your till to the Universal Till marketplace; claiming links the store to YOUR account so you get the online back-office on my.universaltill.com (your shops, fleet view).
keywords: [register, claim, cloud, marketplace, store, subscription, plan, pair, pairing code, re-pair]
routes: [/settings/cloud/move/{id}]
---

# Store registration & claiming

Registering connects your till to the Universal Till marketplace; claiming links the store to YOUR account so you get the online back-office on my.universaltill.com (your shops, fleet view).

## How to use it

1. Settings → Tills & devices → Shop and sync shows the store identity. There is no Register button: once setup is finished the till registers itself in the background (see below). On a joined till, the main till registers it for you: this card then says it is registered through the main till, and claiming is done on the main till.
2. The Universal Till Merchant Terms (version merchant-terms-v1.0) are accepted when you claim the store, when you use a paid feature and when you download a plugin (the plugin page shows a box to tick). A till that is already registered shows the box under Shop and sync with an **Accept terms** button: tick the box ("I accept the Universal Till Merchant Terms (version merchant-terms-v1.0)"; "Read the terms" opens them in a new tab) and press it. You accept once per terms version: afterwards the card shows "Terms accepted: version v0.1-draft" with the date instead of the box. If the till is offline, your acceptance is kept on the till and the card says it has not reached the cloud yet; press **Send to the cloud** once you are back online. Selling is never affected.
3. Click Claim this store to get a short code (valid 15 minutes).
4. Sign in to your Universal Till account on another device and enter the code there.
5. Once the store is claimed, the card says "This store is linked to your Universal Till ID." and the Claim button is gone (with a link to My stores). If this till was removed from the shop or must be paired again, open **Reconnect this till to a shop** on the same card and enter a pairing code: it replaces only this till's cloud connection; its sales, products and settings stay. Until the store is claimed (or while the till has not yet heard either way), the Claim button and the open Pair form stay as they were.

<!-- plan-purchase -->

Alongside the code, the till shows a QR code and a link to the claim page: scan the QR with your phone, or open the link, and claim from there: the link opens my.universaltill.com with your shop already filled in, so you only sign in and enter the code. This is the only way to claim on a shell that cannot open a browser.

<!-- /plan-purchase -->

The Google Play and App Store versions of the app show the code as text only: type it in on another device.

## Automatic registration and the Privacy card

Every till registers itself once setup is finished, with no question to answer and no button to press. It does this in the background, never during a sale, and keeps trying (waiting longer between tries, up to ten minutes) until the cloud answers; a till that is offline at the end of setup carries on selling and registers when it is back online. The setup wizard's last screen, and Settings → **Privacy**, say exactly what the till tells Universal Till:

- When it starts on a new day or after an update, when you install a plugin or change these details: your shop name, the till's name, your country and town or city, whether it is your main till, its software version, release channel (how this copy was installed), system type, language, how long it has been running and a random till code. Nothing of this is sent before the till has shown you the notice.
- Your address and contact details only while you share them (see [Shop details and sharing](/help/shop-details)).
- When the till updates itself, or a plugin is installed, updated or removed: which version or plugin changed, and when. The till keeps these in a short queue and sends them with its next check-in; it never sends anything when it is switched off.
- Never your sales, customers, staff or items.

A till set up before this existed shows the same notice once: the link in the status bar opens it, and it also counts as shown when you open Settings → Privacy. The till registers only after the notice was shown. A till that showed the earlier version of the notice shows the new one once in the same way, and sends its shop name, till name and town or city only after that. A manager can switch off **Send usage facts** there: the till then stops sending your shop name, till name and town or city, registers nothing and reports nothing about itself on its own (cloud features you use still connect), and the card says **Paused** until you switch it on again. Switching it off also asks us to delete your shop name, till names and town or city from the Universal Till cloud: if your shop has no account with us, we usually do this when the till next reaches us, but keep a record of name changes for up to 12 months. In any case, email support@universaltill.com to have everything we hold deleted. The till tells the cloud that you switched it off as soon as it can reach it, and keeps trying when it starts (for up to 30 days) until the cloud confirms; that notice, with no names, is the only thing it sends on its own. The card also shows whether the till is registered and when the cloud last answered it.

## Subscription

Settings → Tills & devices → Shop and sync (the plan part, managers only) shows your plan as this till last heard it from the Universal Till cloud, the date it is paid until and when it was last confirmed. Selling, receipts and reports on the till are free on every plan and never stop because of the subscription.

- Local (free): nothing to do, the card just says you are on the free plan.
- Active: your plan, the date it is paid until and the last confirmation.
- Subscription not confirmed: the till couldn't confirm your plan with the cloud for more than 7 days, so paid features (such as cloud sync, managing products from a browser and managed TSE set-up) are paused. Check the till's internet connection; this clears by itself once it connects.
- Subscription ended: your subscription is no longer active, so paid features are paused until it is active again. For 90 days after the plan was last paid, a till whose subscription has ended checks with the cloud by itself once an hour, so it usually picks up a renewal within the hour. To see it straight away, press Check now on this card or on the paused-features notice in Settings → Tills & devices → Shop and sync (managers and admins only): the till asks the cloud and shows the answer in place, either the date the plan is now paid until or that it is still not active. On a till registered through the main till, press it on the main till: this till gets the renewal from there.

In the last two cases a chip appears in the status bar, and Shop and sync and Receipt signing (TSE) say in place which of their features are paused. Nothing is hidden, and a TSE that is already set up keeps signing receipts.

<!-- plan-purchase -->

**Renew or change plan** (managers and admins only) is on this card, on the paused-features notice in Shop and sync and on the status-bar chip. It opens a panel over the screen you are on. The till first asks the cloud for your current plan: if it was already renewed (for example in your Universal Till account), the panel shows the date it is paid until straight away, with Change plan if you want a different one. Otherwise choose Renew current plan or Choose a plan and scan the QR code with your phone: you pay on your phone, never on the till. While the code is shown the till checks every 20 seconds, for up to 10 minutes, and switches to your new plan as soon as it arrives. Close (or Escape) takes you back to exactly where you were. A till registered through the main till renews from the main till.

<!-- /plan-purchase -->

## Cloud sync is part of the paid plans

Registering and claiming are free, and so is the plugin store. Keeping the till in sync with your online account (sales figures, the product list, changes made on my.universaltill.com) is part of the paid plans. While the shop is not on one, the till does not sync with the cloud, and Settings → Tills & devices → Shop and sync says that cloud sync is off. It only checks in briefly when it is installed, after an update, and when it is first started each day.

1. Once the shop is on a paid plan, the till finds out when it is next started on a new day, or sooner when someone on it registers it, pairs it, installs a plugin or generates a claim code. You can also press **Check for a paid plan** in Settings → Tills & devices → Shop and sync (a manager or admin approves it). Cloud sync then starts within a minute and keeps running by itself.
2. If the plan ends, cloud sync stops after the till's next check-in. Selling never depends on it: every sale works offline either way.

## When did this till last sync? (Sync now)

On a till with cloud sync, the status bar at the bottom of the screen shows when the till last heard from the cloud: "Synced just now", "Synced 5 min ago", "Synced at 14:05", or "Not synced yet". After 10 minutes without an answer it turns amber. Selling carries on either way, and every sale works offline.

1. Changes made on my.universaltill.com reach the till at its next sync. On some plans they arrive within seconds; otherwise within about 2 minutes.
2. Not willing to wait? A manager or admin presses **Sync now** in the status bar. The till asks the cloud straight away and the time updates within a few seconds. If the till is offline, it says "Still trying — sales keep working offline" and syncs once the connection is back.
3. If the chip is amber and says "Some updates are waiting to reach the cloud", something this till sends to the cloud (for example what an add-on shows online) has not arrived yet. Selling is not affected. Most of the time the till tries again by itself. If the cloud turned the data down (for example because it was too large), the till does not send it again: it waits until the add-on has new data to send. If the chip stays amber for more than an hour, check the internet connection and that the shop's plan includes the feature.
4. On a phone, open ☰: the status row is at the bottom of the menu.
5. On an iPhone the app syncs only while it is open. Open it to pick up changes.
6. An additional till does not show this. It gets the shop's changes from the main till (see the main-till light in its status bar).

## When this till loses its connection to your shop

A till that the cloud stops accepting **reconnects by itself**: you do not need to pair it again, and you do not need to do anything. It never blocks a sale. The till keeps selling, keeps every sale it still has to send, and the status bar says what is happening, in one short line. **Pairing again with a code is only the last step, and only for the cases below where the till says so.**

**The till fixes it by itself (nothing to press):**

- **Reconnecting…**: the till is getting its connection back right now, usually within a couple of minutes. When it is done, a short message says **This till is connected to your shop again**, and Settings → Tills & devices → This till shows **Reconnected by itself on** the date. Settings → Backups says "Copies to your account are paused while this till reconnects. They start again by themselves."
- **Reconnects at** a time (later today) or **Reconnects on** a date: the till waits until then and reconnects by itself. You can ignore it, or use a code to be quicker.

**The till needs a person (one button, never more):** the status bar shows a short line and one button after a dot. The same words and the same button are on Settings → Tills & devices → This till and in Settings → Tills & devices → Shop and sync. Tap the status-bar line to go to the button's page.

- **Needs a code to reconnect** → **Reconnect with a code**: the till can't prove who it is (for example it was restored from a backup, copied, or moved to a new phone). On my.universaltill.com open Tills, choose this till, press **Make a code**, and type the code in Settings → Tills & devices → Shop and sync → Reconnect this till to a shop. A till restored onto a new device always needs a code once: that is deliberate, so a copy of your till cannot connect as your till. The old device, if it is still in use, keeps its own connection.
- **Can't reconnect by itself** → **Register as a new shop**: the shop has no online account to make a code with. Registering creates a new shop for this till: its sales stay on this till, and what it sent online before stays with the old shop.
- **Removed from your shop** → **Enter a code**: the shop's owner removed this till from the account on purpose. Its sales are saved on the till and it can still sell. Ask the shop owner for a code to connect it again.
- **Replaced by …** or **Another till is the main till** → **Join as an additional till**: another till is now the main till of your shop. This till can still sell, but its sales no longer reach your account until you join it to the main till as an additional till (see Multiple tills).
- **Moved to …** → **Open Shop and sync**: this till now belongs to another shop. Enter a code from that shop there to connect it.
- **Shop deleted from its account**: the shop was deleted online. Selling works and sales stay on the till. The till says until when the owner can restore the shop on my.universaltill.com, and offers **Download your data** (a backup of this till's data) and **Check again**. If the owner restores the shop, the till reconnects by itself within a day, or straight away when you press **Check again**.
- **Shop permanently deleted** → **Download your data** or **Register as a new shop**: the undo period is over and the shop cannot come back. Selling still works and sales stay on the till. Download your data first, then register this till as a new shop.
- **In use on two devices** → **Open Shop and sync**: this till's data is in use on two devices and only one can stay connected. Keep using one, reconnect it with a code, and set the other up again as a new additional till.

A cashier sees the same words without a button, followed by **Ask a manager**: a manager opens Settings and presses the button. Settings → Tills & devices → Shop and sync has the code field open when you arrive from a button. **Reconnect this till** and **Register as a new shop** there are for a shop with no online account.

## When Claim this store or Accept terms fails

The card says what went wrong in one line; selling is never affected:

- **Accept the Universal Till Merchant Terms to register this till**: the terms box on the plugin's page was not ticked, so nothing was sent. Tick it and try again.
- **Tick the box to accept the Universal Till Merchant Terms**: on an already registered till, Accept terms was pressed without ticking the box, so nothing was recorded or sent. Tick it and press Accept terms again.
- **Couldn't reach the cloud. Your acceptance is saved on this till**: the acceptance is kept on the till; check the internet connection and press Send to the cloud again.
- **The Universal Till cloud is not available for this shop**: the cloud does not serve this shop. On a joined till this comes from the main till. The till keeps working offline.
- **No cloud address is set up on this till**: the till was installed without a cloud address, so it can't register. Ask whoever installed it to set one up.
- **Another registration attempt is still running**: the till is already registering in the background. Wait a moment and try again.
- **Registration failed** or **Could not get a claim code**: the till could not reach the cloud. Check the internet connection and try again.

## Pair with a shop (reconnect with a code)

Use this when the shop already exists in the Universal Till cloud and this till should join it, or when the status bar says **Needs a code to reconnect**, **Removed from your shop** or **Moved to …**. A till that merely lost its connection does not need this: it reconnects by itself first (see above).

1. In the shop's cloud account, choose "Pair a till" (or "Pair again" for a till that is already listed) to get a pairing code (8 characters, valid 15 minutes, single use).
2. On this till, open Settings → Tills & devices → Shop and sync → Reconnect this till to a shop, enter the code and press Pair. If this till is already connected to a shop, it first asks you to confirm that you want to replace that connection and shows the code you typed, so you can check it; Cancel changes nothing. A manager or admin approves it afterwards.
3. The till replaces only its own cloud connection: it gets a credential of its own and keeps its device ID when the shop still knows this till and its key; otherwise it joins as a new device. Sales, products and settings stay on the till, and selling keeps working offline the whole time.
4. On a joined till, the code must come from the same shop as its main till; a code for another shop is refused and nothing changes. A refused, expired or wrong-shop code changes nothing: the till stays connected as it was, and you can try again with a fresh code. A joined till is registered again through its main till.

## Rejoin as the same till (reinstalled or new device)

Use this when this device (or a reinstall of it) is a till the shop already lists, for example after the till was wiped or its data folder was lost. Reinstalling alone never makes it the same till again: the shop owner has to say so.

1. On my.universaltill.com, sign in again if asked, open Tills, click the till (it must be switched off, not seen for 15 minutes), choose **Rejoin** and read out the code (single use, about 15 minutes).
2. On a fresh install, type the code on the setup page **I already set up my shop online**. On a till that is already set up, open Settings → Tills & devices → Pair with a shop and type it there.
3. The till shows "This makes this device the till *name* (main till) of *shop*" with **Rejoin as *name*** and **Cancel**. On an installed till it also names the identity it gives up, and asks for a manager's PIN. Nothing changes before you confirm and the cloud has answered.
4. After that this device has the same Till ID, name and role as before, and my.universaltill.com keeps one row for it, not two. The old installation stops working for good. Products, staff names and settings of a shop that keeps them in the cloud come back by themselves; sales history, customers and PINs come only from a backup file. Receipts take a new number prefix, so no receipt number repeats.

Never automatic: no code, no takeover, and a till that is still switched on and connected is never taken over. A satellite or additional till cannot rejoin as a main till here.

If every till of the shop is gone, the owner chooses **Start over with a new till** on my.universaltill.com (Tills): it lists the tills it retires for good, then gives a code that works on the setup page's Main till choice and makes the new installation the shop's main till. To put a new device in place of a dead main till instead, the owner uses **Replace this till** on that till's row.

## Moving this till into another shop

Where the Universal Till cloud offers it, pairing a till that already belongs to a shop with a code from another shop you own **moves** the till into that shop instead of adding it as a second till. The till keeps its identity, and its sales history, products and settings go with it: the two shops become one. Nothing moves until a manager or admin approves it on the till itself.

1. Enter the code under Pair with a shop and press Pair. The till asks you to confirm the move, then shows the move page. The till stays in its shop and keeps selling while the move waits.
2. On the move page, check the shop it moves into and the time the request expires (about a day). To approve, type that shop's name and press **Approve move**, then enter a manager's or admin's PIN. **Decline** also asks for a PIN. A cashier can't open the request or act on it.
3. Until someone decides, managers and admins see a banner on every page except the sale screen: "*shop* asked to move this till into their shop". **Review** opens the move page. On every page, the sale screen included, everyone (cashiers too) sees a **Till move waiting for a manager** chip in the status bar. It names no shop and changes nothing; for a manager or admin, tapping it opens the move page. It goes away once the move is decided, cancelled or expired.
4. After approval the till says "Moved into *shop*"; the cloud account shows the merged history within a few minutes. Selling never stops.

Good to know:

- Approving sends all of this shop's sales history to the other account. Support never asks you to do this; decline a move you did not ask for.
- The till must be online to approve or decline. Offline, the buttons are off and nothing is sent later.
- Three wrong PINs decline the move. If the owner cancels it in the cloud account, or nobody decides in time, the banner says so and nothing changes.
- A move is refused, with nothing changed, when this till's shop has other tills, a fiscal device, a paid plan or another owner, when the two shops use different currencies or keep their data in different regions, or when the code was not made by the other shop's owner. The message says which.
- "This till's approval key changed" means the till cannot sign moves: contact support. A till whose old shop no longer recognises it and that has sales is not paired as a new till (its sales would be left behind); contact support to merge it.

## When the cloud knows this till but will not sign it in

A shop with no owner account has no pairing code, so the cloud decides by the till's **approval key** (a key the till keeps in its own data folder, never in a backup). Selling is never affected. What you see depends on the state:

- **Cloud sign-in lost** (status bar): the till's cloud sign-in was refused three times. A manager opens Settings → Tills & devices → Shop and sync. The device ID and the **key fingerprint** (32 characters in groups of four) are shown there, always, to managers only. Tap **Reconnect this till**: the till proves its key and gets a new sign-in in the same shop. If that is refused, the card says why (never the cloud's raw text).
- **The cloud knows a different key for this till**: the key on this till is not the one the cloud holds (for example after restoring the data onto new hardware, or a damaged key file). Ask support to allow it. Read them the device ID and the key fingerprint from Settings; support matches both against the shop's fleet row (shop name, till name, version) and lets in one reconnect for 24 hours, once, only for a till holding that key. If this till is still registered (its cloud sign-in was lost) and they cannot match it, or you would rather not wait, use **Register as a new shop**. A till that is not registered yet does not offer Register as a new shop; ask support.
- **This till was in use recently** (**Cloud reconnect paused**): for a till on an older version that never reported a key, the cloud refuses a re-registration while the till was in use in the last 72 hours. This is a weaker check: an unpaid till often contacts the cloud rarely, so it can be past 72 hours while still selling. The till tries again by itself after the date shown. Support can allow one reconnect sooner, the same way.
- **The cloud could not do this right now**: nothing changed; try again later.
- **This till's software is too old to prove its identity**: update this till, then try again.
- **Too many tries**: wait a few minutes.

**Register as a new shop** (below Reconnect, with a confirmation and a manager's or admin's PIN) leaves the old shop behind in the cloud with this till's earlier cloud history, gives the till a new device ID and registers it as a new shop. Sales on the till stay on the till. It cannot be undone. It needs the cloud: if the cloud cannot be reached or refuses, nothing changes and the till stays as it was. A till whose database was wiped already has a new device ID and registers as a new shop by itself. A shop that has an owner re-pairs the till instead (Pair with a shop).

## The shop's currency

A shop created in the cloud account (my.) takes its currency from its country. When the main till of such a shop has not completed or voided a sale yet, it switches to the shop's currency by itself at its next cloud sync (waiting while a sale is in progress or parked), and the switch is recorded in the audit log. Joined tills follow the main till.

Once a till has a sale, it never changes its currency by itself: that would relabel every amount already recorded. It keeps selling in its own currency, a manager sees a **Currency differs from shop** chip in the status bar (hold the pointer on it to see both currencies), and the cloud account lists the same problem for this till. Tap the chip to open Settings → Currency and change it there once that is safe for your records. The chip goes away as soon as the two match. A currency this till version doesn't know is never switched to; it is shown the same way until the till is updated.
