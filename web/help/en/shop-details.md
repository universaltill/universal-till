---
id: shop-details
title: Shop details and sharing
section: Setting up your shop
order: 145
public: true
routes: [/notice-read]
summary: Your shop's town or city, address and contact details, what the till sends to Universal Till, and how to stop sharing.
keywords: [shop details, use my current location, gps, geolocation, address, city, town, location, phone, email, website, contact, share, sharing, privacy, opt out, untick]
---

# Shop details and sharing

![Shop details card](img/shop-details-card.png)

Settings → **Shop details** holds where your shop is and how to reach it. A manager can change it any time; a cashier is asked for a manager PIN.

## Town or city (always sent)

The setup wizard asks for your **town or city** on the country step, and you need it to finish setting up. It is never filled in for you from your internet connection. Every till sends your shop name, the till's name, your country and your town or city to Universal Till, together with the other facts listed under "What this till tells us" (the same notice is on the wizard's last screen, in Settings → Privacy and on this card). Nothing is sent before the till has shown you that notice.

A till set up before this step existed asks a manager once: when you open an admin page (Settings, Reports, …) you are first asked for the town or city, then taken on to the page you opened. Selling is never interrupted and a cashier is never asked.

## Address and contact details (optional)

The wizard's last step before "All set!" asks for your shop's street, building number or name, postcode, a contact name, the shop phone, the shop email and your website. Every field is optional: **Skip for now** leaves them empty and records nothing. You can add or change them later on this card. A website without `https://` gets it added for you.

### Fill in the address from where you are

If this till is registered with Universal Till and you are online, the card shows **Use my current location** above the town or city. Pressing it asks your device where it is, once. The till sends that position through Universal Till's servers to an address lookup service (OpenStreetMap data) and fills in the town or city, street, number and postcode for you to check and change. Nothing is saved until you press **Save**. Universal Till does not keep your position, only the address you save.

The button is not shown, or says "Location is not available. Type the address instead.", when:

- the till is offline, or **Send usage facts** is off (Settings → Privacy);
- your browser or device has location switched off, or you declined it. A till opened over plain `http` from another computer on your network is also refused by the browser; the till's own screen works;
- no address is known for the spot, or the lookup is busy. Wait a few seconds and try again, or type the address.

Typing the address always works.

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
