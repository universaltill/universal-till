---
id: printing
title: Receipts & printing
section: Running the business
order: 230
public: true
summary: Prints receipts, invoices and end-of-day reports on a thermal receipt printer or a regular office printer; kitchen orders can print to a separate printer; also covers shelf/price labels and what to check when nothing prints.
# No routes: of its own. The printer setup fields live inside Settings
# (/settings), a page already claimed by display.md's routes: — the
# settings.html card has its own {{ helpLink "printing" }} hint instead of
# a competing routes: claim. Reprinting a receipt happens from a page
# already claimed by reports.md (/journal/{receipt}), and the kitchen/
# receipt print-failure warnings live on a page already claimed by
# order-status.md (/orders). This is a related but distinct accepted gap
# from ut-docs#900's /locations /registers case (see the comment in
# web/help/en/inventory.md): #900 is a topic whose OWN route is never
# screenshotted; this topic legitimately claims NO route at all, because
# every surface it documents already belongs to another topic's page.
keywords: [printer, receipt, kitchen, labels, paper, reprint, nothing printing, test print, print again, receipt again, printer not working, no receipt, open the drawer, open the cash drawer, without a sale, price tags, shelf labels, till roll, lost the receipt, lost receipt, customer lost the receipt]
---

# Receipts & printing

Prints receipts, invoices and end-of-day reports on a thermal receipt printer or a regular office printer; kitchen orders can print to a separate printer.

## Connect a receipt printer, step by step

Use these steps if you have never set up a printer before. You need a manager or admin login, because only they see the **Find printers on this network** and **Print test receipt** buttons. A cashier is asked for a manager's PIN when saving. Do these steps on the till that should print.

### A printer on WiFi or a network cable

1. Switch the printer on and load the paper.
2. Connect the printer to the same WiFi or network as the till. The printer's own manual says how.
3. On the till, open **Settings → Receipt printer**.
4. Under **Connection**, choose **Network (IP)**.
5. Tap **Find printers on this network**.
6. When your printer appears, tap **Use for receipt printer** (not **Use for kitchen printer**). Its address is now filled in for you.
7. Tap **Save printer**. The test in the next step uses the saved settings.
8. Tap **Print test receipt**. A short slip that says "TEST PRINT" comes out.

If no printer appears in step 5, type the printer's address into **Printer address** instead, for example `192.168.1.50`. The printer's manual says how to find it. You do not need to type `:9100` at the end: the till adds it.

### A printer plugged into the till by USB

1. Switch the printer on, load the paper, and plug its USB cable into the till.
2. On the till, open **Settings → Receipt printer**.
3. Under **Connection**, choose **USB device**.
4. In **Device path**, type where the printer is plugged in. On a Linux till or a Raspberry Pi this is usually `/dev/usb/lp0`. If your till is not a Linux or Raspberry Pi till, use **Network (IP)** or **Regular printer** instead.
5. Tap **Save printer**.
6. Tap **Print test receipt**.

### An ordinary office printer

1. Make sure the printer already works from this computer, for example by printing a document.
2. On the till, open **Settings → Receipt printer**.
3. Under **Connection**, choose **Regular printer (system / HP, plain text)**. If a warning says this till cannot print this way, choose **Network (IP)** or **USB device** instead.
4. Leave **Printer address** empty to use the computer's default printer.
5. Tap **Save printer**.
6. Tap **Print test receipt**.

An office printer prints plain text only: it cannot print shelf labels with barcodes.

If the test slip does not come out, see "Nothing is printing" below. The sections below explain every printer setting in full.

## Setting up your printer

1. In Settings choose your printer's **Connection**: **Network (IP)** for a WiFi/Ethernet thermal printer, **USB device** for one plugged in (e.g. `/dev/usb/lp0` on Linux/Pi), or **Regular printer (system / HP, plain text)** to send receipts as plain text to your computer's own default printer instead — put a specific printer name in Address to target one, or leave it blank for the default. On a till with no printer set up in its operating system (for example a kiosk built from the till image), Settings shows a warning under **Connection** when **Regular printer** is picked: choose **Network (IP)** or **USB device** for the receipt printer instead (see item 4 under "Nothing is printing").
2. Don't know your network printer's address? Use **Find printers on this network** to scan for it instead of typing it in by hand — a manager-only button next to the printer address fields. It only finds printers that advertise themselves as AppSocket/JetDirect (the common type for network receipt printers); an IPP-only printer, or one connected by USB, won't show up and still needs its address or device path entered manually.
3. Use **Print test receipt** to check the connection — it prints a short "TEST PRINT" slip on whichever printer is currently configured. It only shows for managers and admins; a cashier viewing this page doesn't see the button at all.
4. A kitchen printer can be set separately so food orders print where they are prepared — the same **Find printers on this network** button offers a candidate for either field. There's no separate test button for it: **Print test receipt** only ever checks the receipt printer above, never the kitchen one. To confirm a kitchen printer genuinely works, ring up an order that reaches it and check the ticket actually comes out.
5. Need more than one kitchen printer — a grill printer and a bar printer, say? See **Kitchen stations** to route categories or individual items to their own station.
6. Kitchen tickets print the order type and station header in the till's configured language, rather than always in English. There's no separate kitchen-only language setting — it follows the till's one configured locale. Printed customer receipts follow the same language too: their labels (totals, payments, refund, VAT and TSE lines) print in it, while amounts and dates keep Western digits. The printed end-of-day (Z) report follows it as well, section by section. Only the Turkish fiscal device's slip names stay as they are in every language. Dates on receipts, end-of-day reports and the receipt designer preview use your shop's date order (for example 06/11/2026 for a UK shop, 11/06/2026 for a US shop). Picking English from the ☰ menu on an English-language shop doesn't change the date order, on screen or on paper.
7. A cash sale opens the cash drawer whether or not a receipt prints: a printed receipt opens it, **No receipt** opens it without printing anything, and with **Never print automatically** it opens as soon as the sale is paid. A cash refund opens it as soon as the refund is done. Without a receipt it opens once per sale, only for a sale paid (partly) in cash, and only on the receipt screen of the sale just taken; skipping the question with **New customer** opens nothing. If **No receipt** cannot open the drawer, the receipt screen says so: open it by hand. Cash drawer still not opening? Most drawers are wired to pin 2 (the default); if yours needs pin 5, set it under **Cash drawer pin** in the printer settings. A Regular (office) printer cannot open a drawer: open it by hand.
8. Currency symbols printing garbled — `€` or `£` coming out as strange characters? Many thermal printers don't understand UTF-8. Since v0.12.12 the till picks this for you: a shop configured in euros or pounds, with a Western European language, sends **Western Europe (CP858 — €/£)** automatically, and a till that was already set up is switched over once, the first time it starts on this version. A shop in euros or pounds with a Croatian, Slovenian or Slovak language sends **Central Europe (Windows-1250)** the same way (pounds only switches when the currency symbol is actually covered — Windows-1250 has no `£`, so a Croatian/Slovenian/Slovak shop in pounds stays on UTF-8); Estonian, Latvian or Lithuanian sends **Baltic (Windows-1257)**; Greek sends **Greek (Windows-1253)**; and Turkish sends **Turkish (Windows-1254)** — Baltic, Greek and Turkish cover both `€` and `£`. You only need **Characters** in Settings → Receipt printer if you want to override that — for example a printer that genuinely does handle UTF-8. This only changes what is sent to the receipt printer — the till's language support on screen is unaffected. A shop billing in Turkish lira (`₺`) stays on **UTF-8**: none of the code pages above can print the lira sign, so switching wouldn't fix the garbling. Arabic and Farsi tills likewise stay on **UTF-8** and are never switched automatically — no single-byte code page here covers those alphabets. Receipts, refunds and invoices with Arabic or Persian text on them do not depend on the printer's letters at all: the till draws them itself (see the next paragraph).

   **Arabic and Persian receipts.** When a receipt, refund or invoice has Arabic or Persian text anywhere on it (a label, the shop name, an item name), the till draws the whole slip as a picture and sends that to a thermal printer: the letters join correctly and lines read right to left, with prices, dates and English words in their own order. There is nothing to switch on. In a shop that uses the till in Arabic or Persian the layout is mirrored (names on the right, amounts on the left); an English receipt with one Arabic item name keeps its usual layout. The drawn slip is made for 80 mm paper, and characters its font does not have (for example Chinese or Russian) print as small boxes. X, Z and shift reports, stock reports, kitchen tickets and gift voucher slips are not drawn yet: they are still sent as text. A **Regular printer (system)** also still receives plain text.
9. **Receipt after each sale** (Settings → Receipt printer) decides what happens to the paper receipt when a sale completes: **Always print** (the default — every sale prints), **Ask the customer** (the receipt screen shows *Would you like a receipt?* with **Print receipt** / **No receipt** — the sale is already complete either way; the usual Print button appears once the customer has answered, for a reprint), or **Never print automatically** (the cashier prints from the receipt screen when needed). Shops in Germany can choose freely among all three, same as everywhere else; the settings page shows a short note that German law requires *offering* every customer a receipt (Ask the customer satisfies this), and that Never print automatically only fits a shop that already offers a digital receipt or holds a tax-office exemption — an installed country plugin can likewise limit the choices to what its market permits.
10. **Print each gift voucher on its own slip** (Settings → Receipt printer, off by default) prints, right after the receipt, one slip for every gift voucher sold in that sale — the shop name and the receipt's header lines such as the address (and logo, if your receipt shows one), **Gift voucher**, its value, **For …** when a name was entered, the barcode (on a Regular printer the number prints as text instead) and **Issued** with the day it was sold, so each voucher can be handed over as a gift. Your own **Text on gift voucher slips** from the [Receipt designer](/help/designer) prints at the bottom of every slip, if you set one. A gift voucher **topped up** in the sale gets a slip too: **Gift voucher top-up**, the amount added (e.g. +20.00), **For …** when the voucher has a name, **New balance**, the barcode and **Topped up** with the day of the top-up. The dates use your shop's date order. Voided vouchers, top-ups taken back by voiding the sale, and top-ups of a voucher voided since get no slip. The slips follow **Receipt after each sale**: if no receipt prints, no slips print either, and they come out in the same print job as the receipt. With no receipt printer set up, or when a print fails and the till opens the browser's print dialog instead, the slips print in that dialog after the receipt, each on its own page, in the same language as the printed receipt (no logo). The print dialog can only print on a printer the device itself knows about; on a till with no printer at all it can only save a PDF (a kiosk set up from the till image with no printer at all doesn't open it: see below), and in the Android app it opens Android's print dialog (a printer needs an Android print service, or choose Save as PDF). To print one voucher's slip on its own, without the receipt, use **Print voucher slip** on the voucher's page — see [Gift vouchers](/help/vouchers).

When there is no receipt printer, or a print fails, the till opens the browser's print dialog instead. The exception is a kiosk set up from the till image with no printer at all: it has nothing the dialog could print on, so the till doesn't open it. The receipt shows **Printer unavailable.** with a **Set up a receipt printer** link to Settings (a cashier sees "Ask a manager to set up a receipt printer." instead), and pressing a Print button elsewhere, such as on an invoice, shows "Nothing was printed. Check that the printer is set up and switched on." with the same link. Receipts and gift voucher slips printed that way are set up to leave out the web address, page title and date, and to print only the receipt — without the till's status bar, buttons or the *Auto-reset* countdown. If your browser still adds them, turn off *Headers and footers* (under *More settings* in Chrome and Edge) in the print dialog.

Until the shop has a name, receipts, end-of-day reports and voucher slips print without a shop-name line. Header lines such as your address still print.

## Opening the cash drawer without a sale (No sale)

With the **No Sale** plugin installed, a **No Sale** button sits under **Plugin actions** on the sale screen. Press it to open the cash drawer without ringing anything up, for example to give change for a note. Nothing prints. A cashier who is not allowed to open the drawer is asked for a manager's PIN first. Every opening is counted: the day's report and the Z report show the number of **No sale (drawer opens)**. If no receipt printer can open the drawer, the button says so: open the drawer by hand.

## Card slip text on the receipt

Some card payment plugins send their own slip text (for example a merchant copy with the terminal's approval details). When one does, the till keeps it with that payment and prints it as a block under the payment lines of the customer receipt, on the screen receipt and on paper, and again on a reprint. A card refund works the same way: if the plugin sends a slip for the refund, it prints on the refund receipt (the sale's own slip is not repeated there). It is plain text with control characters removed; a slip longer than 4,096 characters is left out whole. If the plugin sends nothing, the receipt is exactly as before. When the main till keeps a copy of every sale on the other tills, the slip goes with the copy, so a till that later takes over as the main till reprints the sale with its slip. A slip that seems to contain a full card number is left out of that copy; the till that took the payment still keeps and prints it.

## Reprinting a receipt

Any receipt can be printed again later — a customer without theirs, a faded slip, or a second copy for a delivery driver. Open the sale from the Journal and use its **Print receipt** button; see "Reconciling a card payment (receipt detail)" in [Reports & end of day](/help/reports) for how to find a past sale there. If the reprint fails, it just shows a plain **"Print failed"** next to the button, without the specific reason — the underlying cause is still one of the ones in "Nothing is printing" below, so use **Settings → Receipt printer**'s own test print to see which one. If **Print each gift voucher on its own slip** is on and the sale holds a valid gift voucher, the page shows two buttons. **Print receipt** prints the receipt and the voucher slips again, carrying their original **Issued** / **Topped up** dates, never the day you reprint (top-up slips included, with the balance as it was right after the top-up; a voucher voided since then is left out), and the reprint's entry in the audit log records how many slips were printed again. **Print without voucher slips** prints only the receipt, and the audit log notes that the slips were left out. On the reprinted receipt itself, a gift voucher voided since the sale — sold in it or topped up in it — prints marked **VOID - not valid** with its number as text, never as a barcode. To print only a voucher's slip, without the receipt, see [Gift vouchers](/help/vouchers).

## Printing shelf/price labels

Print a barcode label for a shelf or a price ticket straight from an item's own entry — no separate label-design step.

1. Open **Catalog**, open the item, and go to its **Print labels** tab (the item must already be saved once — a brand-new, unsaved item shows a hint instead of the form).
2. Choose **Whole item** or one specific **Variant** — a variant label carries that variant's own price and barcode (e.g. "Apples Large" scans as the large apples, not the item's base code), so pick the exact size/flavour you're labelling.
3. Set **Copies** (1–50; a blank or invalid number is treated as 1, and anything typed over 50 is capped at 50) and press **Print labels**.
4. An item or variant with no barcode and no SKU has nothing to print — the button reports **"This item has no barcode or SKU to print"** instead of sending a blank label; give it one on the Variants tab first (see [Catalog, variants & barcodes](/help/catalog)).
5. Any operator can print labels — it's normal floor work, not a manager action.
6. An item marked **Sold by weight** prints its price per kg too (e.g. "£1.50 per kg"), alongside the name and barcode. A variant of a weighed item (e.g. a large size) shows its own per-kg price the same way.

Labels go to whichever printer is set up above (the receipt printer, not the kitchen one) — the same "Nothing is printing" causes below apply here too, e.g. the button reports a plain **"Print failed"** if no printer is configured yet. **Labels cannot print at all on a Regular printer (system) connection** — the button explains why: **"Shelf/price labels need a Network or USB receipt printer — a Regular printer (system) connection cannot print the barcode."** This is permanent, not a gap waiting on a fix — a shelf label's whole content is a scannable barcode, and a regular office printer can only receive plain text, not the raster codes a receipt/barcode printer draws. Switch to Network or USB device in Settings → Receipt printer to print labels.

## Kitchen tickets

A completed sale automatically sends a kitchen ticket the moment the sale finishes — there's nothing to press. If the kitchen printer (or a station's printer) is unreachable, the order still completes, but that order shows a **⚠ Kitchen print failed** warning on the Orders board so it's never silently lost. Fix the printer, then use the **Resend kitchen ticket** button next to the warning on that order's row to send it again — the same board used to view and update the order. A successful resend clears the ⚠ on the board's next refresh (within 15 seconds); a failed one leaves it in place so you know to check the printer again. See [Order status (kitchen progress)](/help/order-status) for how the matching **⚠ Receipt print failed** warning works (that one clears by reprinting the receipt from the Journal instead).

## Nothing is printing

Work through these in order — they cover the printer failures Settings → Receipt printer's own **Print test receipt** button reports in detail. A few other buttons (a Journal reprint, the receipt designer's own test print, and a label print for any of the causes below) share these same underlying causes but only ever show a bare "Print failed" — if one of those fails, run **Print test receipt** in Settings → Receipt printer to see which of the causes below it actually is. (A label print has one further failure that isn't one of these — printing on a Regular printer (system) connection — with its own specific message; see "Printing shelf/price labels" above.)

1. **No printer configured yet.** Settings → Receipt printer's Connection is still **Off**. Pressing Print test receipt reports "Print failed: printer is off — pick a printer type first" — pick Network, USB device or Regular printer above and save first.
2. **A network printer's address is wrong, or the printer is unreachable** (powered off, on a different WiFi network, wrong IP). Print test receipt tries for a few seconds, then reports something like `Print failed: printer connect 192.168.1.50:9100: dial tcp 192.168.1.50:9100: i/o timeout` (or "connection refused" if something answers on that address but isn't listening for prints) — the address it names is exactly what's typed in Printer address, so check that first, then that the printer is actually on and on the same network. **Find printers on this network** (above) is the fastest way to confirm the right address.
3. **A USB device path is wrong, or the printer isn't plugged in.** Device mode reports the exact path it tried, e.g. `Print failed: printer open /dev/usb/lp0: open /dev/usb/lp0: no such file or directory` — check the printer is plugged in and powered on, and that the path matches what the operating system actually calls it (this can change if it's unplugged and replugged into a different port). A path that exists but the till isn't allowed to write to reports a permissions error the same way.
4. **Regular printer (system) mode has nothing set up to print to.** This mode hands the receipt to your computer's own printing system — if that system has no default printer, or the named one isn't there, the message names what the operating system itself said went wrong, the same way as above. If Settings → Receipt printer already shows a warning under Connection, this till has no printer set up in its operating system at all — switch to Network (IP) or USB device. (Shelf/price labels never work in this mode, by design, with their own explicit message — see "Printing shelf/price labels" above.)
5. **The printer is out of paper.** The till has no way to tell — a successful "Test receipt sent — check the printer" message, or a completed sale's silent print, only confirms the bytes were sent; the till can't see the printer's paper sensor. If everything above checks out but nothing physically comes out, check the paper itself before anything else.
6. **A kitchen order failed but the receipt printer is fine, or vice versa.** They're two separate printers with two separate warnings — a **⚠ Kitchen print failed** or **⚠ Receipt print failed** tag on the Orders board tells you which one to look at; fixing one never automatically retries the other. See "Kitchen tickets" above and [Order status (kitchen progress)](/help/order-status).
7. **Receipts aren't printing on their own, but Print test receipt works.** Check **Receipt after each sale** above — it may be set to **Ask the customer** or **Never print automatically** rather than Always print.
8. **No receipt prints at all, and the sale screen shows a shadow mode notice.** In a country where a till running in shadow mode must give customers no receipts or invoices (see [Country settings](/help/country-settings)), the till records every sale but never prints a receipt, shows a short **Sale recorded** card after payment instead of the receipt, and answers a Journal reprint or the receipt designer's test print with a message saying why. This is not a printer fault: **Print test receipt** and kitchen tickets still print.
