---
id: designer
title: Receipt designer
section: Running the business
order: 240
public: true
summary: Customise what your receipt shows — logo, header/footer text, your own text for gift voucher slips, and which sections print — with a live preview and a test print before you commit.
routes: [/receipt-designer]
keywords: [receipt, logo, logo position, layout, footer, header, preview, print test, tracking QR, gift voucher slip, voucher slip text, staff name, VAT number]
---

# Receipt designer

Customise what your receipt shows — logo, header/footer text, and which sections print — with a live preview and a test print before you commit. Managers and admins only: Settings → **Receipts & printers** has its own **Receipt designer** card, and only a signed-in manager or admin sees its **Open the receipt designer** button; a cashier sees **Only a manager can change the receipt design.** in its place, and opening the page's address directly just sends a cashier back to Settings.

## How to use it

1. Open Settings → **Receipts & printers**, find the **Receipt designer** card and tap **Open the receipt designer**. The **← Receipts & printers** button at the top of the designer takes you back there.
2. Fill in up to three **Header lines** (address, phone number, VAT number — whatever you want printed above every sale) and a **Footer message** (e.g. "Thank you!") — all four fields are capped at 42 characters so they fit a narrow receipt roll. Under the footer, **Text on gift voucher slips** is your own wording for the gift voucher slips — for example where the voucher can be used, or that it can't be exchanged for cash. It can be up to 4 lines and 160 characters, and **Save design** refuses (and saves nothing, not even your header or footer changes) if it is longer, with a message saying so; shorten it and save again. It prints at the bottom of every gift voucher slip — a sold voucher, a top-up, a slip printed again from the voucher's page, and the browser print dialog's version — and never on the receipt or the test print. It prints exactly as you type it, in the language you typed it. Text in a script your printer can't print comes out as `?`; check with a real sale or a **Print voucher slip** from the voucher's page (see [Gift vouchers](/help/vouchers)). Leave it empty for no extra text.
3. Tick which sections print: **Show item codes (SKU)** next to each line, **Show who did each item (staff name)** — the name of the staff member picked for each line, after the item name (see [Staff (who did it)](/help/staff); lines with nobody picked print as before), **Show the VAT number at the bottom (set under Invoices)** — the VAT number you entered under Settings → Invoices, as a last line on the receipt (see the note on VAT below), **Show subtotal and tax lines** (this also shows the **Vouchers issued** row on a sale that sold gift vouchers), **Show the receipt barcode** (needed for scan-to-refund — turning this off means a receipt can't be scanned to start a refund), **Show the logo at the top (screen and print)** with **Logo and shop name** beside it to pick where the logo sits (**Logo left, name right**, **Logo centred, name under it**, or **Logo right, name left**), and **Order tracking QR (Shop plan and up)**: a QR code on each sale's receipt that the customer scans to follow the order on their phone (see [Customer order tracking](/help/customer-order-tracking); it only prints on the Shop, Pro or Multi-location plan, and never on refund receipts, voided sales or an additional till's receipts). That box is greyed out for now, with the note **Available once order tracking moves to our cloud.** No receipt carries a tracking QR until then, and saving the designer keeps whatever was chosen before.
4. The **Preview** on the right updates automatically as you type or tick a box (about a third of a second after you stop) — it's a sample sale, not a real one, so nothing about it touches your actual data. Once you type slip text, a sample gift voucher slip appears under the sample receipt in the preview, with your text at the bottom and today's date after **Issued**; the preview shows even text that is too long, so you can see what to cut. The labels in the preview (receipt number, payment, totals) are in your shop's language, the same as on printed receipts, even when you use the till in another language.
5. **Print test receipt** sends a real receipt — including any change you haven't saved yet — to your configured printer right now, so you can hold the paper copy before committing to it. It includes the logo if **Show the logo at the top (screen and print)** is ticked (see Logo, below). It uses the same printer set up in Settings → Receipt printer, so it fails for the same underlying reasons as a test print from there — but this button's own failure message is just "Print failed," with no further detail. If it fails here, run **Settings → Receipt printer**'s own test print instead and check "Nothing is printing" in [Receipts & printing](/help/printing) for what the detailed message means.
6. **Save design** is what actually changes real customer receipts from then on — Print test receipt never does this by itself. Until you press Save, real sales keep printing the previous design even while the preview and test prints show your new one.

## Logo

- Upload a logo below the main form: PNG works best (simple black-on-white art prints sharpest); JPEG and GIF are also accepted. A picture up to 4096 × 4096 pixels is fine — the till shrinks it to a receipt-sized copy when you upload it (the browser makes a very large picture smaller before sending it, and the file sent can be up to about 4 MB). A bigger picture is refused with **"that image is too large: use one up to 4096 × 4096 pixels"**. The file is checked by actually reading it as an image, so a renamed non-image file is refused with **"that file could not be read as an image"**.
- Uploading (or removing) a logo takes effect immediately — it doesn't wait for Save design. Whether it shows is controlled by **Show the logo at the top (screen and print)**: once saved ticked, the logo is at the top of every receipt, both the one on the screen after a sale and the printed one. A test print follows the box as it is right now, saved or not.
- **Logo and shop name** places the logo on the left with the shop name beside it on the right, centred with the name under it (how receipts always looked), or on the right with the name on the left. The preview shows the logo in the chosen place as soon as you change it.
- Ticking the logo box before you've uploaded anything doesn't error — nothing extra shows until a logo exists.

## VAT number on receipts

- The number comes from Settings → Invoices; the designer never edits it. With no VAT number there, the box changes nothing.
- A shop with a VAT number already gets **VAT No:** and the number near the top of every printed receipt. The printed receipt never repeats it at the bottom, so ticking the box does not print it twice; the box adds it at the bottom of the receipt shown on screen after a sale and of the preview.

## What can go wrong

- **The page redirects you back to Settings with no error message.** This means you're signed in as a cashier, not a manager or admin — there's no PIN prompt to unlock it here, unlike most other manager-only actions in the till.
- **Print test receipt fails.** It shares the exact printer setup with Settings → Receipt printer, so every cause in [Receipts & printing](/help/printing)'s "Nothing is printing" section can be the reason — but this button only ever shows a bare "Print failed," not the specific reason. To see which of those causes it actually is, run the test print from **Settings → Receipt printer** instead.
- **Arranging sale-screen buttons isn't done here.** This page only designs what prints on receipts. To arrange the quick-sale buttons and product grid shown on the sale screen, see [Quick Buttons](/help/till-designer) instead — a separate page, despite the similar name.
