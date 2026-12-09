---
id: hardware-tse
title: Hardware signing card (TSE), set-up and daily use
section: Setting up your shop
order: 114
public: false
summary: "Choose the hardware signing card as this shop's provider, set the card up once with its PIN and PUK codes, see its state, and export its log every day. Test mode only for now."
routes: [/ui/settings/fiscal-provider, /ui/fiscal/device, /ui/fiscal/device/setup, /ui/fiscal/device/unblock, /ui/fiscal/device/export]
keywords: [tse, signing card, pin, puk, export, germany, fiscal, hardware, provider]
---
# Hardware signing card (TSE), set-up and daily use

This feature is **off by default** and ships for **testing only**. Germany is not live yet, so signatures made with this set-up are for testing. The page exists only on the **main till**, in a build that includes the card driver, with the feature switch on.

## Choose the provider

**Settings > Fiscal / TSE provider** (also under **Menu > Administration**, shown once the choice is available on this till) lists the ways this shop can sign its sales. **None** is the default. **Hardware TSE** needs a signing card plugged into this main till. Changing the provider needs the owner's PIN, and only when nothing is open: no open shift, no sale on hold and no open transaction on the card. Leaving the hardware provider also needs a saved, checked export that covers everything the card signed. Satellite tills show the choice but cannot change it.

A cloud signing service appears as its own card, with a **Connect** button, only when a signing add-on for it is installed. Choosing it works the same way (owner PIN, nothing open). See [Connect a cloud signing service](/help/cloud-signing-connect) for entering its account id and access token.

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

## Good to know

- Exports larger than one block of the card's memory, the card self-test, the certificate end date and offline signing are not confirmed on a real card yet; the page says "not confirmed on this device" where that applies.
- Per system notes (Linux, Windows, Mac, Android) say how the card shows up on each computer.
- This page describes what the till does. It does not say that your shop meets its legal duties.
