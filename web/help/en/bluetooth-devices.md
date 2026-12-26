---
id: bluetooth-devices
title: Bluetooth devices
section: Connecting & extending
order: 236
public: true
summary: Pair a Bluetooth barcode scanner or scale with the till from inside the POS — scan, tap Pair, done — without ever opening the operating system's settings.
keywords: [bluetooth, scanner, barcode, scale, pair, pairing, HID, wireless, forget, wireless scanner, barcode scanner]
routes: [/bluetooth-devices]
---

# Bluetooth devices

Pair a Bluetooth barcode scanner or scale with the till from inside the POS — scan, tap Pair, done — without ever opening the operating system's settings.

## Pair a scanner or scale, step by step

Use these steps if you have never paired a Bluetooth device before. You need a manager login (or an admin login), because **Bluetooth devices** only shows in the menu for them. Do these steps on the till itself, with the device next to it. On an iPhone or iPad, follow the iPhone note under **Good to know** instead.

1. Switch the scanner or scale on. Charge it first if its light does not come on.
2. On the till, open **Bluetooth devices** from the menu.
3. Tap the **+** button (**Pair a device**) beside the search box. A window opens.
4. Put the device in pairing mode. Its manual says how: on most scanners you hold the trigger, or scan the "pairing" barcode printed in the manual. Its light usually starts to blink.
5. Tap **Scan for devices**. Wait about ten seconds while the till looks.
6. Find your device in the list. A scanner is usually marked **Scanner / keyboard**. If the list is empty, check the device is still in pairing mode and tap **Scan for devices** again.
7. Tap **Pair** next to it. Keep the device switched on and close to the till.
8. When the window says **Paired**, tap the **X** (**Close**) button at the top of the window. The device is now in the list on the page.
9. Test it. For a scanner, open the sale screen and scan the barcode of an item you sell: the item is added to the sale.

You only do this once. From now on the device reconnects by itself whenever it is switched on near the till. If the till shows a message on the page instead of the **+** (for example that Bluetooth is switched off), follow that message first; the notes under **Good to know** explain each one.

## How to use it

1. Open **Bluetooth devices** from the menu (manager only). The list shows everything already paired with this till, with its address and whether it is connected right now. Use the search box to filter it.
2. Tap the **+** beside the search box to pair a new device. Put the device in pairing mode (most scanners: hold the trigger or scan the "pairing" barcode in their manual), then tap **Scan for devices**. The scan takes about ten seconds and lists what it finds; devices that look like a scanner or keyboard are marked **Scanner / keyboard**.
3. Tap **Pair** next to the device. The till pairs it, trusts it and connects it in one go; the device leaves the search results and shows in the paired list once you close the window (you can pair another one from the same scan first). From now on it reconnects on its own whenever it is switched on nearby — a scanner works like a plugged-in one from that moment.
4. To remove a device, tap its row in the list and use the trash (**Forget**) button in the window that opens; the till asks you to confirm. It is no longer trusted or connected and will not reconnect until you pair it again.

## Good to know

- Nothing is ever paired by the scan alone — a device joins the till only when you tap **Pair** on it.
- If the device asks for a PIN, it cannot be paired from here. Almost every Bluetooth scanner and scale pairs without one; for the rare one that insists, ask your installer.
- A device that is out of range or switched off simply shows as *not connected*; that never stops a sale or anything else on the till.
- On a till with no Bluetooth (no adapter, or the Bluetooth service not running) the page says so and the **+** button is off — nothing else changes.
- On an Android till (a tablet), the page works the same way, with three things Android itself imposes:
    - **If Bluetooth is switched off**, the page says so and offers **Turn on Bluetooth**. Android then asks you to confirm — no app is allowed to switch the radio on by itself, so the confirmation is not something the till can skip.
    - **The first time**, the page says this till has not been allowed to use Bluetooth yet and offers **Allow Bluetooth access**; Android asks only when you press it. If you decline, the page says so and you can press it again; if you chose "don't ask again", it takes you to the app's own permission screen.
    - **Forget** may not work from inside the app. Android gives apps no supported way to remove a pairing, so on some Android versions it succeeds and on others the page tells you plainly and gives you **Open Bluetooth settings** to do it there. Either way it never claims to have unpaired a device that is still paired.
- Those three buttons only appear on the till itself. If you open this page from another computer on the network, you still see what is wrong, but the change has to be made on the till.
- **On an iPhone or iPad**, the page does not scan or pair. iOS lets only its own Settings app pair a barcode scanner or keyboard: open **Settings → Bluetooth**, put the scanner in pairing mode and tap it there. Once paired it types into the till like a keyboard, with nothing to set up on this page. Bluetooth receipt printers and scales can't be used from an iPhone or iPad; use a network (Wi-Fi or Ethernet) receipt printer instead.
- Pairing and forgetting are recorded in the audit trail with who did it.
- **Scanning slowly, or the first scan not found?** A Bluetooth scanner sends a barcode one character at a time; at the usual factory speed a 13-digit code takes about a second to arrive. The till waits for the whole code, so a short pause in the middle of a scan no longer cuts it off. A scan only ever rings up an item whose barcode, quick-button code or item code matches exactly; it never searches item names, so a misread says *Item not found* instead of adding something else. To make scans faster, set the scanner's Bluetooth transmit speed to its highest setting; most scanners do this by scanning a setting barcode from their manual.
