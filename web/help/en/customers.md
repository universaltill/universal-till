---
id: customers
title: Customers
section: Everyday selling
order: 26
public: true
summary: Add, edit and remove customers by hand, keep delivery and billing addresses with their history, see their past visits with the items bought, and keep private notes.
keywords: [customer, customers, client, visit, history, notes, phone, barber, salon, last visit, add customer, edit customer, remove customer, VAT number, company, invoice, delivery, address, visit note]
routes: [/customers, /customers/{id}, /customers/new, /customers/{id}/edit, /customers/{id}/addresses/new, /customers/{id}/addresses/{aid}/edit]
---

# Customers

The **Customers** page lists the customers this till knows. Open it from the **Customers** tile on the Menu (on a barber or salon shop it sits with the everyday tiles; on other shop types it is under **More**). Tap a name to see that customer's page.

Customers arrive by import (or sample data) or you add them by hand: tap **Add customer**. A shop with no customers sees an empty list with **Add customer** and **Import customers**, and no search box until there is someone to find.

## Finding a customer

The list is in name order, 50 at a time; tap **Load more** for the next 50. Type in the search box to filter by name or by phone number; the search stays in the page address, so Back from a customer's page returns to the same results. The name search ignores capital letters but keeps accents, so "zoë" finds "Zoë" and "zoe" does not. A phone search works with or without spaces and the leading zero: "07700 900123" and "900123" both find the same number. The **Last visit** column shows the date of the customer's most recent completed sale.

## Adding and editing a customer

**Add customer** opens a short card: name (required), phone, email and the tick **Customer agreed to get offers and news from this shop**, which starts unticked and is never ticked for you. Tick it only when the customer told you yes, and only for the way your shop will send them (for example email or text message). Never tick it for them, and never make it a condition of a sale or a discount. The till records the date you ticked it and sends no messages itself. Untick it as soon as they ask you to stop, however they ask (a reply, a call, at the counter). **+ Add address** on the same card opens one address (see below) so a new customer can be saved with a first address. **Edit** on the customer's Info tab opens the same card and nothing else: addresses and notes are changed on the customer's page.

If the email or phone matches a customer you already have, the till shows who and asks before saving a second one. If someone else saved the same customer first, nothing is overwritten: the form says so and you reopen it. The change history records which fields were changed, never what they contained. Adding and editing works on the main till (or a till that stands alone); on an additional till the form is read-only with a banner that says so.

## Customers on the sale screen

On the sale screen the person icon in the footer attaches a customer to the sale: type two letters of the name or four digits of the phone and tap the customer. The list shows only a name and the last three phone digits. **Remove from sale** detaches them. Managers can also add a new customer from there; a cashier can too when **Settings → Customers → Cashiers may add customers** is on (it is on by default for a barber or salon shop).

### The customer card

Once a customer is on the sale, the footer shows their card: the name, the first line of the newest note (with when and by whom it was written, or **No notes yet**) and two buttons. **Notes** opens all notes, newest first, with a box to add one; **History** opens the customer's 10 most recent visits (date, receipt number, total and what they had), **All purchases in the journal**, and, for a manager, **Open customer page**. Both open in a panel over the sale screen: the sale stays exactly as it is, and **Close** brings you back to it. **Remove from sale** sits beside the card.

Anyone at the till can read the card of the customer on the current sale (only that customer: other customers' notes need a manager). Adding a note needs the same right as adding a customer at the till (a manager, or a cashier when **Cashiers may add customers** is on). Notes are changed or deleted only by a manager on the customer's page. Notes work without the internet; on an additional till they are read-only. They are never printed on a receipt or shown on the customer display.

### Customers in a plugin's screens

A plugin you allowed to **pick customers** (for example an appointment calendar) shows the same customer box in its own forms: type two letters of the name or four digits of the phone and tap the customer, or pick one of your **Recent** customers. Once chosen, the box shows the customer card (newest note, **Notes**, **History**) and a **Change** button. **New customer** opens a short form (name, phone, email; the offers tick is for a manager only and starts unticked). The customer is added only when you save the plugin's form. If the phone or email already belongs to a customer, that customer is used instead of adding a second one; if it belongs to more than one, nothing is added and the box asks you to search and pick the right one. Adding needs the same right as on the sale screen (a manager, or a cashier when **Cashiers may add customers** is on), and a cashier may add at most 30 customers an hour.

The plugin only gets the customer's id and first name. Phone, email, address and notes stay in your customer list. A plugin can also put its visit's customer on the current sale; it never replaces a customer you already chose. **Remove from sale** still works as usual.

## A customer's page

The top shows the name and **Remove customer**. Three tabs sit below.

### Info

The first tab: a card with the phone, the email (tap to call or write) and whether the customer agreed to offers and news (**Agreed to offers and news**, or **Not recorded**), where **Edit** opens the short edit form; the last note with **All notes**, which opens **Purchases & notes**; and the current **Delivery address** and **Billing address** as two cards. **Edit** fixes the address in place (a typo); **Delete** asks **Delete? Yes | No** right there and moves the address to the history, so past orders keep it. **+ Add address** opens the address form: choose **Delivery** or **Billing**; a new address of a type becomes the current one and the old current one of that type moves to the history automatically (a note shows **Replaces** and the old address). On a Delivery address, **Also use for billing** makes the same address the billing address too. The delivery phone and delivery instructions (such as a door code) belong to the Delivery address; the VAT number and billing contact belong to the Billing address.

To fill an address quickly, start typing the address or the postcode in the search box on top of the form: matching addresses are suggested (the typed text and the country are sent to an address service, never the customer's name), tap one to fill the fields, or choose **Enter the address manually**. Every address has the same boxes: **Country**, **Region / state**, **Town or city**, **Postcode**, **Company name** (optional), **Address line 1**, **Address line 2** (optional) and **Add another line** (opens **Address line 3** and **Address line 4**). Each level narrows the next: the country gives the list of its regions, and **Town or city** opens with the biggest towns of that country and region; type to narrow them. **Not in the list: type it** at the end of the region list, and any town you type, are always accepted. The till never empties or changes what you typed or saved. When you pick another country or region, a region, town or postcode that the address data has elsewhere gets a note beside it, such as **Please check: Leeds is not in our list for Germany**. You can save it as it is; the note goes away when you change the text or when it fits. Regions and towns are shown with their local name (Bayern, München) and are found by the English one too (Bavaria, Munich). The country starts as your shop's country and shows its full name, such as United Kingdom; to change it, tap the box and type part of the name to filter the list. The country names, region list, town suggestions and postcode hints come from address data the till downloads from the cloud in the background (the status bar says **Updating address data** while it runs); they are only suggestions, you can always type your own, and until the data has arrived the region and the town are plain boxes. When you pick another country, the till fetches that country's data in the background too (and the countries already saved on customer addresses); the suggestions for it switch on by themselves when it arrives, and a country with no data stays free text.

### Purchases and notes

The latest visit is on top, then the notes, then older visits. A visit is a sale with this customer on it, newest first, with the date and time, the receipt number, the total and every line with its quantity. When a line records who did it (see [Staff](/help/staff)), the name follows the item. Sales cleared by a history reset still show, without a link to the journal. **Voided** marks a sale cancelled after it was completed; **Return** marks a refund made from the sale history, shown under the customer who bought the original sale. The page shows the most recent 100 purchases. **All purchases in the journal** opens the journal narrowed to this customer; the journal also shows the customer on every sale and finds a customer's sales when you type the name in its search box.

**+ Add note** keeps a short private note about the customer, or, under a visit, about that sale ("asked for the long cut"). Each note shows when it was written and by whom; **Edit** changes it and **Delete** removes it after **Delete? Yes | No**. A note holds up to 1,000 characters and a customer up to 500 notes. Notes are private to your staff and are never printed or shown to the customer.

### Address history

A read-only list of every address the customer has had: the type, the dates, how many orders used it, and the address. An old order keeps the address it had. The history is erased only by **Remove customer**.

On an additional till the whole page is read-only under a banner, and that till lists only the visits rung up on it.

## Who can see this page

The page shows contact details and notes, so it needs the **Data management** permission (Users, then Permissions). Managers and admins have it by default. A cashier does not, and sees neither the tile nor the page.

## Removing a customer

**Remove customer** on a customer's page (or in the list) asks you to confirm and then for a manager PIN. It erases the customer's details, every address (history included) and all notes for good; their past sales stay in your reports without a name. It cannot be undone. The same erasure is also available in **Settings → Data management**.

For a shop on a paid plan these details are also kept in your cloud copy and are removed from it by the same erasure.
