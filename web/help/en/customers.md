---
id: customers
title: Customers
section: Everyday selling
order: 26
public: true
summary: Find a customer by name or phone, see their past visits with the items bought and who did them, and keep private notes such as how they like their hair cut.
keywords: [customer, customers, client, visit, history, notes, phone, barber, salon, last visit]
routes: [/customers, /customers/{id}]
---

# Customers

The **Customers** page lists the customers this till knows. Open it from the **Customers** tile on the Menu (on a barber or salon shop it sits with the everyday tiles; on other shop types it is under **More**). Tap a name to see that customer's page.

Customers arrive on the till by import into your shop (or with sample data). There is no way to type a new customer in by hand on this page yet, so a shop with no customers sees an empty list that says so, with no search box until there is someone to find.

## Finding a customer

The list is in name order, 50 at a time; tap **Load more** for the next 50. Type in the search box to filter by name or by phone number; the search stays in the page address, so Back from a customer's page returns to the same results. The name search ignores capital letters but keeps accents, so "zoë" finds "Zoë" and "zoe" does not. A phone search works with or without spaces and the leading zero: "07700 900123" and "900123" both find the same number. The **Last visit** column shows the date of the customer's most recent completed sale.

## A customer's page

The page shows the contact details the till holds (phone, email, address, postcode, and since when), their **Notes**, and their **Visits**.

### Visits

A visit is a sale with this customer on it, newest first, with the date and time, the receipt number, the total and every line with its quantity. When a line records who did it (see [Staff](/help/staff)), the name follows the item. Sales that were cleared from the till by a history reset still show here; they are shown without a link to the journal.

Two tags mark a visit that is not a plain sale: **Voided** for a sale that was cancelled after it was completed, and **Return** for a refund made from the sale history: it shows under the customer who bought the original sale, with the refunded amount. Sales still open or on hold are not shown. The page shows the most recent 100 visits and says so when there are older ones.

### Notes

Notes are private to your staff, for example how someone likes their hair cut. They are never printed on a receipt or shown to the customer. Type in the box and tap **Save notes**; the limit is 2000 characters, and on the on-screen keyboard the Enter key starts a new line.

Notes are part of the customer record, which the main till shares with its additional tills. They can be changed on the main till (or on a till that stands alone) only. On an additional till the notes show read-only under a banner that says so, and that till lists only the visits rung up on it. If a till becomes an additional till while its notes box is open, **Save notes** answers "Not saved" and shows the stored notes.

## Who can see this page

The page shows contact details and notes, so it needs the **Data management** permission (Users, then Permissions). Managers and admins have it by default. A cashier does not, and sees neither the tile nor the page.

## Erasing a customer

Erasing a customer's personal data is done in **Settings → Data management**, and the page links there. After an erasure the customer disappears from this list, and their past sales stay on the till without a name.
