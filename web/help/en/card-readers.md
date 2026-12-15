---
id: card-readers
title: Card readers
section: Everyday selling
order: 21
public: true
summary: Set up the card readers a till can use, of any provider, so a cashier can choose which one takes each card payment.
keywords: [own terminal, external terminal, card reader, terminal, readers, reader id, provider, stripe, sumup, self-order reader, which reader]
routes: [/settings/card-readers]
---

# Card readers

Set up the card readers a till can use, of any provider, so a cashier can choose which one takes each card payment. The list is saved on this till only: a reader's ID belongs to a device, so another till has its own list.

## How to use it

1. Open **Settings → Payments** and tap **Card readers**. Only a manager or admin can; a cashier only sees the choice at the till.
2. To add a reader, enter a **Reader name** staff will recognise (for example "Front counter", up to 40 characters), choose its **Provider**, and enter its **Reader ID** exactly as your provider shows it in its dashboard or on the reader (letters, numbers and `. _ : -` only, starting with a letter or a number). Tap **Add reader**.
3. To change the order the cashier sees, use **Move up** and **Move down**. To rename a reader, change its name and tap **Rename**.
4. If a reader is the one the self-order screen should use, tick **Use for the self-order kiosk**. Only one reader can have it. The self-order screen never shows a list of readers: with one reader it uses that one, with several it uses this one, and with several and none ticked it says card payment is not available and asks the customer to see staff.
5. To remove a reader, tap **Remove reader** and confirm. Past sales and refunds are not affected.

### Find readers (Stripe)

If your shop uses Stripe, tap **Find readers** instead of typing an ID. The till asks your Stripe account which readers it has and shows them with their name, whether they are online, and whether they belong to test or live mode. Tap **Add reader** on the one you want. A reader that is already in the list says **Already added**.

- **Test shop:** if exactly one reader is online, the till adds it for you, named **Card reader (name)**. Tapping **Find readers** again never adds it twice. With several readers you pick.
- **Live shop:** the till never adds a reader by itself. You pick.
- If you typed something that is not a reader ID (for example the name printed on a simulated reader), the till says **Not a reader id** and shows your account's real readers so you can take one in one tap.
- A reader in test mode is refused while your card account is live, and the other way round. Nothing is charged and Stripe is not asked.

When your shop connected Stripe through the Universal Till Stripe App, the main till (or a single till) fetches a short-lived access token by itself. It is kept in memory only, never saved, and other tills in the shop never receive it. It costs nothing extra and no money passes through us.

A till that already had a reader ID saved in its payment plugin's settings gets that reader added automatically (tagged **Imported from plugin settings**). Payment plugins no longer show that field; the saved ID is kept only so older tills keep working. If you remove that reader, the saved ID is cleared as well, so card payments do not fall back to the reader you just removed; the confirmation says so.

On a test shop, opening this page also asks each provider's plugin which readers your account has. If exactly one of them is online and that provider has no reader on this till yet, it is added for you, named as your provider shows it. With several readers you add the one you want yourself, and a live shop never adds one by itself. A reader you removed is not added back. A plugin that cannot list readers yet changes nothing here.

Only payment plugins that support several readers appear in **Provider**. A reader of an older plugin is listed with a note that the plugin needs an update; it keeps working as before until you update it.

Using a phone as a card reader is set up on the main till; its additional tills can send a sale to those phones too (see [Tills](/help/multitill)). A till holds at most 32 readers. Readers restored from a backup are kept but must be checked before use, because reader IDs are device specific.

A reader the till talks to needs an internet connection to take a payment; the **Which reader?** list at the till says so under each reader. **Your own terminal** (below) works without internet.

## Where to find the Reader ID

The **Reader ID** is the name your card provider gives the reader. You copy it from the provider and type or paste it here. It is not a password, so it is safe to show.

### Stripe reader (Stripe Reader S700 or S710, BBPOS WisePOS E)

A Stripe Reader ID starts with `tmr_`, for example `tmr_FDOt2wlRZEdpd7`.

1. Make sure the reader is switched on and connected to the internet.
2. If the reader is not in your Stripe account yet, add it by following Stripe's own reader setup guide.
3. Sign in to your Stripe Dashboard on a computer or phone.
4. Find your readers in the Dashboard. They are usually under **Terminal**. If you cannot find them, search the Dashboard for "Readers".
5. Open the reader you want. Its ID starts with `tmr_`.
6. Copy the ID.
7. On the till, open **Settings → Payments → Card readers**.
8. Type a **Reader name**.
9. Choose **Card (Stripe)** as the **Provider**.
10. Paste the ID into **Reader ID**.
11. Tap **Add reader**.

A Stripe reader that connects by Bluetooth or USB (such as the BBPOS WisePad 3) cannot be added here yet.

### SumUp reader (SumUp Solo)

A SumUp Reader ID usually starts with `rdr_`. It comes from pairing the reader with your SumUp account, using a pairing code from the reader. A pairing code runs out after 5 minutes. The till cannot do this pairing for you yet: follow SumUp's own help for connecting a Solo, and keep the Reader ID it gives you.

1. On the till, open **Settings → Payments → Card readers**.
2. Type a **Reader name**.
3. Choose **Card (SumUp)** as the **Provider**.
4. Paste the ID into **Reader ID**.
5. Tap **Add reader**.

Other SumUp readers (for example Solo Lite or Air) connect by Bluetooth and cannot be added here.

## Your own terminal

If you already have a card terminal that is not connected to the till, add it so cashiers can record its payments. In **Settings → Payments → Card readers**, enter a name and tap **Add your own terminal**. It needs no provider and no reader ID, and it works without internet. It appears under **Which reader?** at the till, never on the self-order kiosk. The till never talks to this terminal: the cashier types the amount into it and then tells the till the result (see [Payments](/help/payments)).

## What can go wrong

- **That reader ID is not valid or is already added** — the ID has a character that is not allowed, is empty, or is already in the list.
- **A payment is still using this reader. Finish that payment first, then remove the reader** — a card payment is running on that reader, or one that could not be confirmed is waiting to be tried again on it. Finish it at the till, then remove the reader.
- **Enter a name of 1 to 40 characters that no other reader uses** — pick another name.
- **The card payment plugin is not installed or not ready** — install the payment plugin first, then tap **Find readers**.
- **Not a reader id** — what you typed is not a Stripe reader ID (they start with `tmr_`). Tap **Find readers** and add the real one.
- **Add a card reader** — no reader is added yet. Tap **Find readers** (Stripe) or enter one below.
- At the till, a card payment that stops with **No card reader chosen**, **That is not a card reader ID**, **This reader is in test mode and the card account is live, or the other way round**, or **The card connection needs attention** was not charged. Choose or fix the reader, or try again in a minute; if the message stays, ask a manager to check the card connection in my.universaltill.com.
- **No installed payment plugin supports several readers** — install or update a payment plugin from the store first.

See [Payments](/help/payments) for how a cashier chooses a reader at the till.
