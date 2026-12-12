---
id: shop-details
title: Shop details and sharing
section: Setting up your shop
order: 145
public: true
routes: [/notice-read]
summary: Your shop's town or city, address and contact details, what the till sends to Universal Till, and how to stop sharing.
keywords: [shop details, find address, postcode lookup, country list, mandatory fields, use my current location, gps, geolocation, address, city, town, location, phone, email, website, contact, share, sharing, privacy, opt out, untick]
---

# Shop details and sharing

![Shop details card](img/shop-details-card.png)

Settings → **Shop details** holds where your shop is and how to reach it. A manager can change it any time; a cashier is asked for a manager PIN.

## Town or city (always sent)

The setup wizard asks for your **town or city** on the country step, and you need it to finish setting up. It is never filled in for you from your internet connection. Every till sends your shop name, the till's name, your country and your town or city to Universal Till, together with the other facts listed under "What this till tells us" (the same notice is on the wizard's last screen, in Settings → Privacy and on this card). Nothing is sent before the till has shown you that notice.

A till set up before this step existed asks a manager once: when you open an admin page (Settings, Reports, …) you are first asked for the town or city, then taken on to the page you opened. Selling is never interrupted and a cashier is never asked.

## Address and contact details

The card is laid out as an address: **Country**, **Postcode** (with **Find address**), **Company name** (optional), **Address line 1**, **Address line 2** (optional), **Add another line** (opens **Address line 3** and **Address line 4**, both optional; they open by themselves when they hold a value), **Town or city**, **Region / state** (optional), then the contact: **Contact name**, **Shop phone**, **Shop email** and **Website**. Every field is required except the website, the company name, address lines 2 to 4 and the region. A field that is empty or wrong is marked under the field, and **Save** stays off, with a line beside it naming what is still to fill in, until everything is valid. The one exception on the free plan: with every address and contact field empty, Save erases them from this till (the town or city stays). Only this card's Save asks for any of this: selling, and everything else on the till, works with these details empty, offline included. A till that already has some of the details shows what is missing and locks nothing.

On a paid plan the business details are required and are shared with Universal Till for your account and invoices, so there is no **Share these details** box and an empty card cannot be saved; **More** shows the full text. If the till cannot tell your plan (offline, or not confirmed lately) it behaves as on the free plan.

The country is the one you chose in setup (it also sets your currency and tax), so it is shown, not changed, here. A shop that has none yet picks it from the list of every country: type part of its name.

The setup wizard's last step asks for the same details and every field there is optional (**Skip for now** records nothing).

### Find the address from the postcode

Type the postcode in any form (`n32sg`, `N3 2SG`, ` n3  2sg `) and press **Find address**. The till asks free OpenStreetMap services (nominatim.openstreetmap.org and photon.komoot.io) for the addresses mapped at that postcode and shows them in a list: tap one and address line 1 (number and street, or the building), the other lines, the town or city and the postcode (in its usual spelling) are filled in. Only the country and the postcode are sent, once, when you press the button; nothing from the answer is stored except what you save. The list shows what volunteers have mapped, so it can be short or incomplete (some postcodes list only a few buildings, or only streets): then pick the street and type the building yourself. Every address found is listed, in a small box that scrolls, with the number found above it (for example "34 addresses"). Type in the **Filter these addresses** box above the list to narrow it as you type: any part of a line matches, such as a house number or a street name, and nothing is sent again. When only the free map answered, a line says "Showing free map results; the full list needs the address service". When the list shows only streets (or hardly any house numbers), a **House number / flat** box sits beside it: type `124` (or `Flat 3, 122A`), then pick the street, and the number is added to it. Rows are listed in street order, then by house number as a number (2 before 10), then flat, and identical lines appear once. **Enter the address manually** is always under the list and takes you to the Address line 1 field. If you are offline, or nothing is found, the card says so and you type the address. Typing it always works.

### Fill in the address from where you are

If this till is registered with Universal Till and you are online, the card shows **Use my current location**. Pressing it asks your device where it is, once: the device uses GPS if it has one, otherwise Wi-Fi or network location. The till sends that position through Universal Till's servers to an address lookup service (OpenStreetMap data) and fills in the town or city, address line 1 and the postcode for you to check and change. Nothing is saved until you press **Save**. Universal Till does not keep your position, only the address you save.

If it cannot work, the card says why: location is blocked (allow it for the app in the device settings), the device could not work out where it is, it took too long, there is no internet, the till's screen is opened over a connection the browser calls not secure (a till opened over plain `http` from another computer on your network; the till's own screen works), or no address is known for the spot. Type the address instead. On the Android app downloaded from the website the device asks once for permission to use the approximate location.

Above the fields is a box, **Share these details with Universal Till**, ticked when you first see it:

- **Ticked:** your main till sends the details you filled in to our cloud at its next connection (straight away when it is online). We use your address and website to see where Universal Till is used and to improve it; your contact details only to contact you about your shop and your service. They are never sold or used for advertising.
- **Unticked:** the details stay on this till only. Nothing is sent.

The line under the fields always says where things stand: shared with Universal Till (with the date it started holding them); not collected yet, when Universal Till is not collecting these details yet, so it does not keep what your main till sends until collecting starts; an earlier copy held, with your latest changes not collected yet; sent but not confirmed; waiting for your main till's next connection; not shared; or "Sharing stopped" while the cloud's copy is being deleted.

## What your till tells us, and reading it

After an update, and on the setup wizard's last screen, the till shows **What your till tells Universal Till**: what is sent, why, that it is never sold, and how to stop. It never stops the till: you can keep selling, and you can read it later. A cashier never sees it, and it never appears over a sale or on a customer screen.

- **I have read this** records that a manager read this notice: which version, when, and on this till. The till also keeps which manager pressed it; we do not receive that. What the notice describes happens whether or not you press it.
- **Remind me later** closes the screen. A manager is reminded up to three times (the next sign-in at least a day later, then a week later), then it stays only as a quiet item in the status bar and on the Settings → Privacy card until you read it. Read it again at any time in Settings → Privacy.
- On the screen, the **Share these details with Universal Till** box acts on its own as soon as you change it: untick it and sharing stops straight away, with no button to press. Neither button changes it. The details you entered are listed next to it, with a link to change them in Settings → Shop details.
- In the setup wizard, **I have read this** is a button beside **Finish**. Finish works either way, and the box for sharing stays on the details step.

## Stopping

Untick the box and press **Save**. The till keeps its own copy, and Universal Till deletes the details from its cloud and from my.universaltill.com when your main till next connects. To remove the details from this till as well, empty the fields and save. While **Send usage facts** is off (Settings → Privacy) nothing of this is sent on its own; a stop you just made is still passed on.

The till keeps a record that sharing was turned on or off (when, and which fields), never the details themselves.

## Reminder

If you skipped the details, a manager sees one reminder a day or more later, at the top of the admin pages (never on the sale screen): "Add your shop's address and contact details so we can help you faster." Dismiss it and it does not come back. It never shows if you chose not to share.


A shop that saved a street and a house number before address line 1 existed sees them joined in line 1 (number first); the old values are kept and nothing you typed is overwritten.
