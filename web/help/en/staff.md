---
id: staff
title: Staff (who did it)
section: Setting up your shop
order: 117
public: true
summary: Keep a list of the people who do the work — the barber who cut the hair, the stylist, the server — and have the till ask who did each item, so the name stays on the sale line, the receipt and refunds.
routes: [/settings/staff]
keywords: [staff, stylist, barber, who did it, served by, commission, employee, roster, staff picker]
---

# Staff (who did it)

Keep a list of the people who do the work — the barber who cut the hair, the stylist, the server — and have the till ask who did each item, so the name stays on the sale line, the receipt and refunds.

Staff are **not** till users: they have no PIN, no login and no role, and adding someone here does not let them sign in. Till logins are set up separately under **Logins & PINs** (see [Users, PINs & shifts](/help/users)).

## How to use it

1. Open ☰ Menu → **Staff (who did it)**. Only a manager or admin sees the tile; a cashier who opens the page's address gets a "manager or admin required" message.
2. Under **Your staff**, type a name in **Add a staff member** and tap **Add**. A name can be up to 40 characters, and two people can't have the same name (the check ignores capital letters, so "alex" and "Alex" count as the same). The list holds up to 60 people.
3. To change a name, edit it in its row and tap **Save**. Sales already made keep the name they were rung up with, so renaming someone never changes past receipts.
4. **Remove from list** takes someone off the picker without deleting them: past sale lines still show their name, and the row stays here marked **Not shown** with an **Add back** button. Removed people still count towards the 60.
5. Turn on **Ask who did it when an item is added** (the **Turn on** button; the chip next to the heading shows **On** or **Off**). From then on, adding an item to a sale opens **Who did it?** — see [Selling & checkout](/help/sell). This switch is for the whole shop: on a till joined to a main till it is saved on the main till, and if the main till can't be reached the page says so and nothing changes.

Each item can also follow this switch, always ask or never ask, whatever the switch says: open the item in the catalogue and set **Ask who did it** (see [Catalog, variants & barcodes](/help/catalog)). The till never asks while the list has nobody on it.

## Where the name shows

- On the sale screen, a small chip with the name sits on the basket line; tap it to change the person or pick **Nobody**.
- On the sale's page in the journal, next to the item.
- On receipts, after the item name, only when **Show who did each item (staff name)** is ticked in the [Receipt designer](/help/designer).
- A refund of the line keeps the same name.
- In **Reports → Reports library → Sales by staff**: each person's sales, items, lines and refunds for any period (see [Reports & end of day](/help/reports)).
- On the end-of-day (Z) report, in the **BY STAFF** section after BY OPERATOR.

## Good to know

- The staff list is kept on each till for now. In a shop with more than one till, add the same names on every till that should offer them. The **Ask who did it** switch itself is the same on every till.
- The same item done by two different people is two lines in the basket, so each line names one person.
- A held sale keeps who did each line when you bring it back.
