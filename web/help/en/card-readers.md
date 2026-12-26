---
id: card-readers
title: Card readers
section: Everyday selling
order: 21
public: true
summary: Set up the card readers a till can use, of any provider, so a cashier can choose which one takes each card payment.
keywords: [allow, permission, pair a machine, pairing code, connect card machine, own terminal, external terminal, card reader, terminal, readers, reader id, provider, find readers, self-order reader, which reader]
routes: [/settings/card-readers]
---

# Card readers

Set up the card readers a till can use, of any provider, so a cashier can choose which one takes each card payment. The list is saved on this till only: a reader's ID belongs to a device, so another till has its own list.

## Connect a card machine: the four steps

For a card machine that pairs with a code (the usual case for a plugin from the store), there is nothing to type on the till except a manager PIN:

1. **Install** the card machine's plugin from **Plugins**. The install screen lists what the plugin may do, including **Connect to the card payment service through Universal Till**; installing it allows that. The plugin connects through Universal Till and never gets a secret key.
2. Open **Settings → Payments → Card readers**. If a card at the top says **(plugin name) needs your permission to connect to the card payment service**, tap **Allow** and enter a manager's PIN. You see this card only when the plugin was installed before this permission was given at install, was added from a file, or had the permission taken away.
3. Under **Connect your card machine**, the plugin's own card is open. Tap **Pair a machine** and enter a manager's PIN. The till shows a six-digit code.
4. **Type the code on the machine** (its screen says where: usually its menu, then POS integrations, then Enter pairing code). The till says **Waiting for the card machine** until the machine answers, then shows it as paired and adds it to the reader list below by itself. You can take a card payment straight away.

The plugin's own page (its tile in the menu) shows the same **Allow** card and the same pairing card.

If the **Allow** card is not there, the plugin is already allowed, or this till is an additional till, a kiosk or a card reader app: pairing is done on the shop's main till (or its single till).

## How to use it

1. Open **Settings → Payments** and tap **Card readers**. Only a manager or admin can; a cashier only sees the choice at the till.
2. To add a reader by its ID, tap **Add a reader by its ID** to open the form. It lists only providers that give you an ID to type; a machine you pair with a code is not in that list, because it is added for you. Enter a **Reader name** staff will recognise (for example "Front counter", up to 40 characters), choose its **Provider**, and enter its **Reader ID** exactly as your provider shows it in its dashboard or on the reader (letters, numbers and `. _ : -` only, starting with a letter or a number). Tap **Add reader**.
3. To change the order the cashier sees, use **Move up** and **Move down**. To rename a reader, change its name and tap **Rename**.
4. If a reader is the one the self-order screen should use, tick **Use for the self-order kiosk**. Only one reader can have it. The self-order screen never shows a list of readers: with one reader it uses that one, with several it uses this one, and with several and none ticked it says card payment is not available and asks the customer to see staff.
5. To remove a reader, tap **Remove reader** and confirm. Past sales and refunds are not affected.

### Find readers

If your card plugin can list readers, tap **Find readers** instead of typing an ID. The till asks your card account which readers it has and shows them with their name, whether they are online, and whether they belong to test or live mode. Tap **Add reader** on the one you want. A reader that is already in the list says **Already added**. If two or more card plugins can list readers, first choose the provider above the button.

- **Test shop:** if exactly one reader is online, the till adds it for you, named **Card reader (name)**. Tapping **Find readers** again never adds it twice. With several readers you pick.
- **Live shop:** the till never adds a reader by itself. You pick.
- If you typed something that is not a reader ID (for example the name printed on a simulated reader), the till says **Not a reader id** and shows your account's real readers so you can take one in one tap.
- A reader in test mode is refused while your card account is live, and the other way round. Nothing is charged and your provider is not asked.

A payment plugin that offers its own setup adds a card under **Connect your card machine**, above the reader list, for example to connect your shop's account with that provider without typing a key. The card is the plugin's own: its buttons, a QR code to scan with your phone, and a short status. Changing the connection asks for a manager's PIN, and the PIN window says what you are approving (such as the account name and its last 4 characters). The card only appears on the shop's main till (or a single till), never on an additional till or a card reader app, and it is hidden when the plugin has nothing to set up. With one or two such cards, a card that needs you (not connected yet, or a step in progress) is open so its button is on screen; a connected card is folded to one status line, and with more cards all start folded. A card that updates by itself (for example while you finish a step on your phone) refreshes quietly and does not move your cursor.

When your shop connected its card provider through that provider's Universal Till app, the main till (or a single till) fetches a short-lived access token by itself. It is kept in memory only, never saved, and other tills in the shop never receive it. It costs nothing extra and no money passes through us.

A till that already had a reader ID saved in its payment plugin's settings gets that reader added automatically (tagged **Imported from plugin settings**). Payment plugins no longer show that field; the saved ID is kept only so older tills keep working. If you remove that reader, the saved ID is cleared as well, so card payments do not fall back to the reader you just removed; the confirmation says so.

On a test shop, opening this page also asks each provider's plugin which readers your account has. If exactly one of them is online and that provider has no reader on this till yet, it is added for you, named as your provider shows it. With several readers you add the one you want yourself, and a live shop never adds one by itself. A reader you removed is not added back. A plugin that cannot list readers yet changes nothing here.

Only payment plugins whose readers are added by an ID appear in **Provider**. A reader of an older plugin is listed with a note that the plugin needs an update; it keeps working as before until you update it.

Using a phone as a card reader is set up on the main till; its additional tills can send a sale to those phones too (see [Tills](/help/multitill)). A till holds at most 32 readers. Readers restored from a backup are kept but must be checked before use, because reader IDs are device specific.

A reader the till talks to needs an internet connection to take a payment; the **Which reader?** list at the till says so under each reader. **Your own terminal** (below) works without internet.

## Where to find the Reader ID

The **Reader ID** is the name your card provider gives the reader. You copy it from the provider and type or paste it here. It is not a password, so it is safe to show.

Your card plugin's own help (on its settings page) says where its provider shows the ID and what it looks like. In general:

1. Make sure the reader is switched on, connected to the internet and added to your provider account (follow your provider's own reader setup guide).
2. Copy the reader's ID from your provider's dashboard, or from the reader's pairing screen.
3. On the till, open **Settings → Payments → Card readers**.
4. Type a **Reader name**.
5. Choose your card plugin as the **Provider**.
6. Paste the ID into **Reader ID**.
7. Tap **Add reader**.

Readers that connect only by Bluetooth or USB cannot be added here yet.

## Pairing a card machine with a code

Some card plugins pair a machine with a six-digit code instead of a Reader ID you copy. The steps are at the top of this page: **Allow**, **Pair a machine**, type the code on the machine. The code stays valid for about ten minutes. While you type it, the till keeps the code on screen and says **Waiting for the card machine**; a slow connection never ends the pairing.

When the machine is paired and your provider reports exactly one machine, the till adds it to the reader list by itself. With several machines you choose: tap **Find readers** and then **Add reader** next to the one you want. A reader you removed is not added back. **Unpair** on the plugin's card stops card payments on that machine until you pair it again. Pairing needs an internet connection and a till linked to your cloud account.

## Your own terminal

If you already have a card terminal that is not connected to the till, add it so cashiers can record its payments. In **Settings → Payments → Card readers**, enter a name and tap **Add your own terminal**. It needs no provider and no reader ID, and it works without internet. It appears under **Which reader?** at the till, never on the self-order kiosk. The till never talks to this terminal: the cashier types the amount into it and then tells the till the result (see [Payments](/help/payments)).

## What can go wrong

- **That reader ID is not valid or is already added** — the ID has a character that is not allowed, is empty, or is already in the list.
- **A payment is still using this reader. Finish that payment first, then remove the reader** — a card payment is running on that reader, or one that could not be confirmed is waiting to be tried again on it. Finish it at the till, then remove the reader.
- **Enter a name of 1 to 40 characters that no other reader uses** — pick another name.
- **The card payment plugin is not installed or not ready** — install the payment plugin first, then tap **Find readers**.
- **Not a reader id** — what you typed is not a reader ID (a reader ID is a short prefix, an underscore and letters or digits). Tap **Find readers** and add the real one.
- **Add a card reader** — no reader is added yet. Tap **Find readers** (if your card plugin can list readers) or enter one below.
- **(plugin name) needs your permission to connect to the card payment service** — the plugin is installed but is not allowed to connect yet (an older install, a plugin added from a file, or the permission was taken away). Tap **Allow** and enter a manager's PIN. Until then its card is empty and it cannot pair.
- At the till, **No card machine is chosen for this till** — a card payment was started but this till has no card machine for that payment method. Nothing was charged. Open **Settings → Payments** and tap **Card readers**: a paired machine is added when you open the page; otherwise pair it or tap **Find readers**.
- At the till, a card payment that stops with **No card reader chosen**, **That is not a card reader ID**, **This reader is in test mode and the card account is live, or the other way round**, or **The card connection needs attention** was not charged. Choose or fix the reader, or try again in a minute; if the message stays, ask a manager to check the card connection in my.universaltill.com.
- **No installed payment plugin supports several readers** — install or update a payment plugin from the store first.

See [Payments](/help/payments) for how a cashier chooses a reader at the till.
