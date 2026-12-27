---
id: hardware-tse
title: Hardware signing card (TSE), set-up and daily use
section: Setting up your shop
order: 114
public: false
summary: "Choose this shop's signing provider and see whether it is ready for real sales. For a till that already uses a signing card: set-up, state and daily export. Test mode only for now."
routes: [/ui/settings/fiscal-provider, /ui/fiscal/device, /ui/fiscal/device/setup, /ui/fiscal/device/unblock, /ui/fiscal/device/export, /ui/fiscal/unsigned-sales]
keywords: [unsigned sales, outage, tse, signing card, pin, puk, export, germany, fiscal, hardware, provider]
---
# Hardware signing card (TSE), set-up and daily use

This feature ships for **testing only**. Germany is not live yet, so signatures made with this set-up are for testing. The **Fiscal / TSE provider** page is switched on by default (an operator can still switch it off with `DE_TSE_PROVIDER_CHOICE_ENABLED=false`). It appears for a manager inside **Menu > Administration** only when the shop's country is one where the shop chooses its signing provider (Germany today) **and** a signing add-on for that market is installed and enabled under **Plugins**. Without the add-on there is no tile and the page does not exist, so install the add-on first. A shop that has already chosen a provider keeps the page, so the owner can always switch back to **None**. A hardware signing card is no longer offered as a new choice. The parts below about the card are for a till that already uses one; it works only on the **main till**, in a build that includes the card driver.

## Choose the provider

**Menu > Administration > Fiscal / TSE provider** lists the ways this shop can sign its sales. **None** is the default, and the one signing service you can choose is **fiskaltrust**. A till that stored one of the older choices, which can no longer be used, shows **None** with a note that an older choice is still saved; change to **None** or choose fiskaltrust to clear it. Changing the provider needs the owner's PIN, and only when nothing is open: no open shift, no sale on hold and no open transaction on a card. Leaving the hardware provider also needs a saved, checked export that covers everything the card signed. Satellite tills show the choice but cannot change it.

A cloud signing service appears as its own card, with a **Connect** button, only when a signing add-on for it is installed. Choosing it works the same way (owner PIN, nothing open). See [Connect a cloud signing service](/help/cloud-signing-connect) for entering its CashBox id and access token.

While the set-up is not finished, the top of the page says **Not ready for real sales**. The till checks this itself: the notice goes away when the account is in production, the start receipt was accepted, a sale was signed and the shop is switched to real sales. You cannot dismiss it. Until then use the till for testing only. On an additional till it stays, because only the main till can sign real sales.

## Set the card up (once)

1. Plug the card in and open **Signing card** > **Set up**. Setting up creates an Admin PIN, an Admin PUK, a TimeAdmin PUK and a TimeAdmin PIN. **Nobody can recover them**, not you, not Universal Till, not the card maker. If a PUK is lost, a locked PIN cannot be unlocked and the card can never be used again.
2. Type the words shown to confirm you understand, then choose your Admin PIN (8 digits, twice). The till does not keep it.
3. The till shows the PUKs and the TimeAdmin PIN **once**. Write them on paper. Nothing has been written to the card yet. Then type the last four digits of each PUK to prove you have them.
4. The till writes the card, sets its clock, registers itself and checks it. Do not remove the card or switch the till off while this runs.

Only the TimeAdmin PIN stays on the till, so the till can set the card's clock without you. The Admin PIN and both PUKs are never stored, logged or sent anywhere. Set-up works on the till itself only, not from another device on the network.

If set-up is interrupted, open the set-up page again and type the codes from your sheet. A card set up on another till can be taken over the same way, with its TimeAdmin PIN.

## Daily use

The **Signing card** page shows one state: ready, no card found, card removed, PIN locked, card full and so on, with the one thing to do about it. While the card is not ready, sales are blocked in a shop that is the system of record, and the owner override described under the fiscal device topics applies. **Export** saves a copy of everything the card has signed to a folder on the till and checks it. Do this every day and keep a second copy on another drive. Sales pause for a few minutes while an export runs.

If a PIN is locked, **Unblock a PIN** takes the PUK from your sheet and a new PIN. After two wrong PINs the till asks you to confirm before a third try, because too many wrong tries lock the PIN.

## Unsigned sales: list and export

A sale that completes while the signer cannot be reached, or while signing is switched off, is recorded as **unsigned** and its receipt says so. Nothing is signed later and nothing about the stored sale is ever changed. **Menu > Administration > Unsigned sales** (managers only) lists those sales with the date and time (in the shop's local time), receipt number, total and currency, the reason the till recorded, the outage it belongs to, and whether the sale was already exported or sent. Filter by the shop's local day, then download the list as **CSV** (opens in a spreadsheet; text cells are protected against formulas) or **JSON** (snake_case names, ISO-8601 times, amounts in minor units such as cents plus the currency). The JSON file also lists the outages of those days; for a spreadsheet, **Download outages (CSV)** gives them as a file of their own. An outage without an unsigned sale is listed too. The files hold no customer details and no card data. In the files, `sold_at` is the sale time in UTC and `exported_at` is when the sale was first included in a download (it is stamped only after the whole download was written without an error, so a download that broke off marks nothing). A sale that was voided afterwards is not listed. A sale that a later check confirmed signed is not listed either; a note under the list says how many there are. Each download is written to the audit log with who, the date range and the number of rows. Below the list, the outage log shows when each outage started and ended, how long it lasted, its cause in plain words (the till was offline, the signer could not be reached, the signer's answer could not be used, the signer did not answer several times in a row, or signing was switched off by the owner) and how many sales were unsigned in it. A record opens by itself when the first sale goes unsigned and closes at the next sale the signer approves; it also closes when the signer answers a check, when signing is switched back on, or when the till restarts. While it lasts it shows "Ongoing" and no duration. The record is kept on this till only; nothing is sent anywhere because of it.

### Sending the list (off by default)

Sending is a separate feature switch, off in every release until the owner turns it on. **Nobody has told us yet who should receive this list or in which format**, so the till has no built-in recipient: with no destination set it sends nothing and says "No destination set yet". The saved address is never shown again, only its host. Leave the field empty to keep it, or use **Clear destination** to remove it. A sale already put into a batch stays in that batch if it is voided later, so a retry carries the same list under the same idempotency key. If a sale in a waiting batch is confirmed signed afterwards, it is dropped and the rest are sent under a new key. A receiver must treat the same key as idempotent: a timeout can mean the batch arrived. Do not enable it in a shop until the recipient and format are confirmed to you in writing. When it is on, you choose **Off**, **Manual** (a **Send now** button) or **Auto** (the till tries again by itself, with growing pauses, while it is offline). The destination must be an https address on the public internet; the till shows the host and asks you to confirm before the first time you enable it. A batch counts as sent only when the destination answers with a success code. Sales never wait for it.

## Good to know

- Exports larger than one block of the card's memory, the card self-test, the certificate end date and offline signing are not confirmed on a real card yet; the page says "not confirmed on this device" where that applies.
- Per system notes (Linux, Windows, Mac, Android) say how the card shows up on each computer.
- This page describes what the till does. It does not say that your shop meets its legal duties.
