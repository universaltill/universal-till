---
id: customers
title: Customers
section: Everyday selling
order: 26
public: true
summary: Add and edit customers, find one by name or phone, see their past visits with the items bought and who did them, record whether they agreed to marketing messages, and keep private notes such as how they like their hair cut.
keywords: [customer, customers, client, add customer, edit customer, new customer, duplicate, marketing, consent, visit, history, notes, phone, barber, salon, last visit]
routes: [/customers, /customers/{id}, /customers/new, /customers/{id}/edit]
---

# Customers

The **Customers** page lists the customers this till knows. Open it from the **Customers** tile on the Menu (on a barber or salon shop it sits with the everyday tiles; on other shop types it is under **More**). Tap a name to see that customer's page.

Customers arrive on the till when you add them here, when they are imported into your shop, or with sample data. A shop with no customers sees an empty list with an **Add customer** button and no search box until there is someone to find.

## Adding a customer

Tap **Add customer** (also offered when a search finds nobody). Only the **Name** is required: a walk-in with just a first name is fine. Phone, email, address and postcode are optional. Tap **Save** and the new customer's page opens.

The till checks what you typed and, if something is wrong, saves nothing, keeps what you typed and marks the field: a name must be on one line and at most 200 characters, an email needs an `@` with text each side and no spaces, a phone number needs at least one digit, an address can be 500 characters, a postcode 16. The phone number is stored as you typed it, and the till also keeps a normalised form (from your shop's country) so that a caller-ID lookup finds the customer at once.

## Changing a customer's details

Open the customer and tap **Edit**. Change any of the details and tap **Save**; **Cancel** leaves without saving. The notes box stays on the customer's page. Each save is recorded in the audit trail as who changed which fields, never the values.

## Marketing messages

The tick box **Customer agreed to get offers and news from this shop** is empty by default. Nothing else ever sets it: not an import, not sample data. Tick it only when the customer has told you yes, for the way your shop will send them offers and news (for example email or text message). Never tick it for them, and never make it a condition of a sale or a discount.

The till records the date you tick it, and the audit trail records who changed it. It does not record how the customer agreed or what they were told, so keep your own note if you need one. The customer's page shows **Marketing messages: Yes, recorded** that date, or **Not recorded**. Saving again while the box stays ticked keeps the original date. Untick it as soon as the customer asks you to stop, however they ask. Erasing the customer erases this too.

The till does not send marketing messages. The box only records that you ticked it; the rules on sending are your shop's to follow.

## Possible duplicates

If the customer you are saving has the same email, the same phone number (in any format) or the same name and postcode as another customer, nothing is saved yet. The form shows the matching customers as links, so you can open them and check. Tap **Save anyway** to save this one as well, or change the details. The till never merges customers.

## Finding a customer

The list is in name order, 50 at a time; tap **Load more** for the next 50. Type in the search box to filter by name or by phone number; the search stays in the page address, so Back from a customer's page returns to the same results. The name search ignores capital letters but keeps accents, so "zoë" finds "Zoë" and "zoe" does not. A phone search works with or without spaces and the leading zero: "07700 900123" and "900123" both find the same number. The **Last visit** column shows the date of the customer's most recent completed sale.

## A customer's page

The page shows the contact details the till holds (phone, email, address, postcode, and since when), their **Notes**, and their **Visits**.

### Visits

A visit is a sale with this customer on it, newest first, with the date and time, the receipt number, the total and every line with its quantity. When a line records who did it (see [Staff](/help/staff)), the name follows the item. Sales that were cleared from the till by a history reset still show here; they are shown without a link to the journal.

Two tags mark a visit that is not a plain sale: **Voided** for a sale that was cancelled after it was completed, and **Return** for a refund made from the sale history: it shows under the customer who bought the original sale, with the refunded amount. Sales still open or on hold are not shown. The page shows the most recent 100 visits and says so when there are older ones.

### Notes

Notes are private to your staff, for example how someone likes their hair cut. They are never printed on a receipt or shown to the customer. Type in the box and tap **Save notes**; the limit is 2000 characters, and on the on-screen keyboard the Enter key starts a new line.

Notes are part of the customer record, which the main till shares with its additional tills. They can be changed on the main till (or on a till that stands alone) only.

## Additional tills

Customers and their notes are added and changed on the main till (or on a till that stands alone). On an additional till the page shows a banner that says so, has no **Add customer** or **Edit** button, shows notes read-only, and lists only the visits rung up on it. If a till becomes an additional till while a form is open, **Save** answers "Not saved" and nothing is written.

## Who can see this page

The page shows contact details and notes, so it needs the **Data management** permission (Users, then Permissions). Managers and admins have it by default. A cashier does not, and sees neither the tile nor the page.

## Erasing a customer

Erasing a customer's personal data is done in **Settings → Data management**, and the page links there. After an erasure the customer disappears from this list, and their past sales stay on the till without a name.
