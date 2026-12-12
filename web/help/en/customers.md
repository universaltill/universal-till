---
id: customers
title: Customers
section: Everyday selling
order: 26
public: true
summary: Add, edit and remove customers by hand, keep business and delivery details, see their past visits with the items bought, and keep private notes, including a note per visit.
keywords: [customer, customers, client, visit, history, notes, phone, barber, salon, last visit, add customer, edit customer, remove customer, VAT number, company, invoice, delivery, address, visit note]
routes: [/customers, /customers/{id}, /customers/new, /customers/{id}/edit]
---

# Customers

The **Customers** page lists the customers this till knows. Open it from the **Customers** tile on the Menu (on a barber or salon shop it sits with the everyday tiles; on other shop types it is under **More**). Tap a name to see that customer's page.

Customers arrive by import (or sample data) or you add them by hand: tap **Add customer**. A shop with no customers sees an empty list with **Add customer** and **Import customers**, and no search box until there is someone to find.

## Finding a customer

The list is in name order, 50 at a time; tap **Load more** for the next 50. Type in the search box to filter by name or by phone number; the search stays in the page address, so Back from a customer's page returns to the same results. The name search ignores capital letters but keeps accents, so "zoë" finds "Zoë" and "zoe" does not. A phone search works with or without spaces and the leading zero: "07700 900123" and "900123" both find the same number. The **Last visit** column shows the date of the customer's most recent completed sale.

## Adding and editing a customer

**Add customer** (or **Edit** on a customer's page) opens a form: name (required), phone, email, an address, and a tick for **marketing consent**. The consent box starts unticked and is never ticked for you; tick it only when the customer agreed to hear about offers. If the email or phone matches a customer you already have, the till shows who and asks before saving a second one. If someone else saved the same customer first, nothing is overwritten: the form says so and you reopen it.

To fill an address quickly, start typing the address or the postcode in the search box on top of the address: matching addresses are suggested (the typed text and the country are sent to an address service, never the customer's name), tap one to fill the fields, or choose **Enter the address manually**.

Two optional blocks sit below:

- **Delivery address**: where the customer lives or receives orders, with an optional delivery phone and free-text instructions such as a door code.
- **Billing address**: VAT number, billing contact and the invoice address. Tick **Same as delivery address** and the billing address is hidden and follows the delivery address (also after a move). The company name sits on the billing address.

The change history records which fields were changed, never what they contained. Adding and editing works on the main till (or a till that stands alone); on an additional till the form is read-only with a banner that says so.

## Customers on the sale screen

On the sale screen the person icon in the footer attaches a customer to the sale: type two letters of the name or four digits of the phone and tap the customer. The list shows only a name and the last three phone digits. **Remove from sale** detaches them. Managers can also add a new customer from there; a cashier can too when **Settings → Customers → Cashiers may add customers** is on (it is on by default for a barber or salon shop).

## A customer's page

The page shows the contact details the till holds (phone, email, address, postcode, the marketing consent line and since when), the business and delivery blocks when filled in, their **Notes**, and their **Visits**.

### Visits

A visit is a sale with this customer on it, newest first, with the date and time, the receipt number, the total and every line with its quantity. When a line records who did it (see [Staff](/help/staff)), the name follows the item. Sales that were cleared from the till by a history reset still show here; they are shown without a link to the journal.

Two tags mark a visit that is not a plain sale: **Voided** for a sale that was cancelled after it was completed, and **Return** for a refund made from the sale history: it shows under the customer who bought the original sale, with the refunded amount. Sales still open or on hold are not shown. The page shows the most recent 100 visits and says so when there are older ones.

### Notes on a visit

Under each visit, **Add a note to this visit** keeps a short private note about that sale ("asked for the long cut"). The box at the top of **Visits** adds a note about a visit that has no sale, such as a phone call or a delivery. Each note shows when it was written and by whom, and **Delete note** removes a wrong one. A note holds up to 1,000 characters and a customer up to 500 notes. Like the other notes, they are never printed or shown to the customer.

### Notes

Notes are private to your staff, for example how someone likes their hair cut. They are never printed on a receipt or shown to the customer. Type in the box and tap **Save notes**; the limit is 2000 characters, and on the on-screen keyboard the Enter key starts a new line.

Notes are part of the customer record, which the main till shares with its additional tills. They can be changed on the main till (or on a till that stands alone) only. On an additional till the notes show read-only under a banner that says so, and that till lists only the visits rung up on it. If a till becomes an additional till while its notes box is open, **Save notes** answers "Not saved" and shows the stored notes.

## Who can see this page

The page shows contact details and notes, so it needs the **Data management** permission (Users, then Permissions). Managers and admins have it by default. A cashier does not, and sees neither the tile nor the page.

## Removing a customer

**Remove customer** on a customer's page (or in the list) asks you to confirm and then for a manager PIN. It erases the customer's details, business and delivery information, notes and visit notes for good; their past sales stay in your reports without a name. It cannot be undone. The same erasure is also available in **Settings → Data management**.

For a shop on a paid plan these details are also kept in your cloud copy and are removed from it by the same erasure.

Every address has the same boxes: **Company name** (optional), **Address line 1**, **Address line 2** (optional), **Add another line** (opens **Address line 3** and **Address line 4**, optional, open already when they hold a value), **Postcode**, **Town or city**, **Region / state** and **Country** (two letters, such as GB).

**Address history.** Editing a customer's address asks **Correct this address** (fix a typo in place) or **Customer moved** (the old address is kept with its dates and a new current address starts). The customer's page shows **Address history** with the dates and how many orders used each address, so an old order keeps the address it had. Erasing a customer removes every address row and the order links with it.
