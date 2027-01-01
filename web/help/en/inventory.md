---
id: inventory
title: Stock & inventory
section: Setting up your shop
order: 120
public: true
summary: Tracks on-hand quantities per item and variant, and what a sale, refund or delivery does to them.
routes: [/inventory, /locations, /ui/inventory/stock-table, /ui/inventory/stock-take]
# /locations is never screenshotted (docs-shots only captures routes[0]) —
# accepted gap, see e2e/tests-docs/lib.js's routedTopics() comment (ut-docs#900).
keywords: [stock, goods, receipt, delivery, adjustment, return, locations, transfer, low stock, reorder, count, stock-take, stocktake, stock count, inventory count, count my stock, how many are left]
---

# Stock & inventory

Tracks on-hand quantities per item and variant, at each of your stock locations. Sales reduce stock automatically, and so does removing a basket line as Comp or Waste (Void does not: nothing left the shop); goods-in, adjustments and refunds record deliveries, corrections and returns; a low-stock alert flags anything running out.

## How to use it

1. Open Inventory to see current stock levels — one row per item (or variant) and stock location. Every active, stock-tracked item is listed, even one you have never received any stock of: it shows 0 at your **Main** location until you record some.
2. Tap a stock row to open the receive/adjust popup prefilled with that row's item and location — there is no separate add button; use the search box or the category filter to find the item, then tap its row. Record a delivery with goods-in; use an adjustment for waste, breakage or count corrections — enter a negative quantity to remove stock (on a touch till, tap the on-screen keyboard's "-" key first). Check the **Location** field before saving: it always targets the location shown, not "wherever this item normally sits" — saving against the wrong location creates a brand-new stock row for that item there instead of changing the row you meant, and the two then sit side by side in the table under the same item name. While the popup is open, the status bar stays visible at the bottom, and the popup has its own **Lock** and exit buttons at the start of its title line, so you can lock the till or leave to the operating system without closing it first (an unsaved entry is not kept when you lock).
3. The inventory page predicts how many days of stock remain and suggests how much to order, from that row's own last 28 days of sales — an item's row from its own direct sales, a variant's row from that variant's own sales, never each other's — see **Low-stock alerts** below for exactly what this needs to work. The reports page carries the same alert as a chip too.
4. Stock locations are shop-wide and always managed from the **main till** — see **Stock locations** below for creating, activating/deactivating and moving stock between them.
5. Tap the filter icon beside the search box to open the category list, then tap a category to narrow the list to items in that category — tapping a category that has sub-categories includes their items too. It combines with the search box; tap **All categories** to clear it.

## Stock-take (counting a location)

Use a stock-take to count what is really on the shelf at one location and set the stock to match, all lines at once. It is a manager job and is done on the **main till**; on an additional (joined) till the button is replaced by a note, because the main till's stock would overwrite a count made there.

1. On **Inventory**, tap **Stock-take**. With one location it starts straight away; with two or more, choose the **Location to count** (your register's location is preselected) and tap **Start counting**. The moment you start is remembered on the till's own clock.
2. Every stock-tracked item (and each variant, for an item sold in variants) at that location is listed with what the till shows **In stock** and a **Counted** box. Type what you find. **Leave a box blank for anything you have not counted — it is left untouched. Type 0 when there is none on the shelf.** A weighed item accepts up to three decimals; a comma works where your language uses one. Arabic and Persian digits (`٤٥٫٥`) work too. Where your language uses a decimal comma and you type a comma or a point followed by three digits, such as 1,234, the till shows under the box, and again in the review, how it read the number. If you counted 1234, type it without a comma or point. An item with variants is counted per variant only.
3. The search box and the category filter still work while you count, and the counts you typed are kept when a row is filtered out. Receive/adjust is not available until you finish or cancel. **Cancel** asks before throwing away typed counts; so does leaving through a link to another page. Counts are not saved anywhere until you apply them, so reloading the page loses them.
4. Tap **Review**. Only the counted lines are shown, with **In stock**, **Counted** and **Difference** (a plus or minus sign, or "No change"). Add an optional note (up to 200 characters; without one the reason is "stock take"), then tap **Apply count**. **Back to counting** keeps everything you typed.
5. Apply saves the whole count or nothing: if any line is refused (for example a fractional count on an item that is not weighed, or an item switched off meanwhile), the review shows which line and why, nothing is saved, and your counts are still there to fix.
6. A summary shows how many lines were counted, how many changed and how many were already correct, and the stock table refreshes.

**Sales made while you count are kept.** The count describes the shelf at the moment you pressed Start; anything sold after that is taken off the counted number. Applying the same count twice changes nothing the second time. A stock-take can hold up to 500 lines — count a big location in sections, applying each one (lines you did not count are never touched) — and must be applied within 48 hours of starting. It works without a network connection. Each change is recorded as a "count" stock movement with your name on it.

## How a sale and a refund change stock

Every sale, self-order or kiosk purchase draws stock from the location assigned to the **register** it's rung up on. Each till has its own register (chosen once in **Settings → Tills & devices → This till**), and a manager can point that register at one of your stock locations in **Settings → Registers** — a kiosk in the back unit at "Warehouse", say, while the counter till stays on "Main". A register with no location assigned draws from your shop's **Main** location, which is what every register starts as, so a shop that never touches the Registers page keeps working exactly as before. There's no per-sale choice of location: a till always sells from its register's location. Completing a sale reduces that location's stock row for each line's item by the quantity sold. If that would take an item below zero there and neither **Settings → Stock → "Sell items without tracking stock"** nor that item's own **Not stock-tracked** flag is switched on, the sale is refused outright with "Not enough stock to complete this sale" and what to do next (a person who may change settings reads where the setting is, anyone else reads to ask a manager) — the basket is left exactly as it was so you can adjust it (remove or reduce the line, or receive more stock first) and try again. The till checks this the moment you choose how to pay, before the card machine, a gift voucher or any other payment is asked, so the customer is not charged for a sale the till refuses. In the rare case the last one is sold on another till while the customer is at the card machine, the sale is refused when it is saved and the card payment is sent back automatically; the refund can take a few days to show on the customer's statement. This is also why receiving a delivery into a location that no register is assigned to can be misleading: no sale ever draws it down, so watch the location your registers actually sell from if it's the one running low. If you retire (deactivate) a location a register was assigned to, that register goes back to selling from Main until you assign it another.

A refund taken from the **Refund** screen (Journal → sale history) adds the returned quantity straight back to the stock row for that item at the refunding till's register location (Main when none is assigned), the moment the refund completes — see **Selling & checkout** for the refund steps themselves. Restocking a refund is always allowed, even for an item that's since gone negative. Opening stock from a catalogue import lands at the importing till's register location the same way, and a sale or refund rung up on a joined till and synced to the main till is applied there against the location of the register that rang it up.

## Low-stock alerts

Two separate signals warn you about running low, and only one needs any setup:

- **Days left**, in the stock table's own column, and the ⚠ chip on the Stock Levels card here and on the Reports page's own header — works out of the box, purely from that row's own last 28 days of sales against how much is left: a fast seller with little stock warns; a row with no sales history of its own simply shows "—", never a guess. Setting an item's **Lead time (days)** on its Catalog **Variants** tab sharpens both the warning window and the suggested order quantity to how long that item actually takes to restock, instead of a flat default.
- **Reorder at**, in the stock table, and the **Low Stock** list further down this page — both are driven by a **Reorder level** set per item on its Catalog **Variants** tab, next to Lead time (days); a catalogue import can also fill it in for new items from a `Reorder level` column (see [Catalog](/help/catalog)). Leave it at 0 (the default) and neither one shows anything for that item ("—" in Reorder at). Set it, and that item's stock dropping below it — including immediately, at zero, for an item you haven't received any stock of yet — puts it on the Low Stock list.
- **Items sold in variants** (size, colour, …) get their own row per variant on both signals, listed separately from the item's own row if it separately carries stock at the item level too (not necessarily next to it) — a variant's stock, and its own sales rate driving Days left, is never folded into or hidden behind its parent item's row (or the other way around), so each variant's own low-stock/reorder state is always visible on its own, from its own sales alone. A variant's row is read-only here: tapping it does not open the receive/adjust dialog, since that dialog does not yet have a way to pick a specific variant.

## Stock locations

Locations (manager only) are the separate physical places you hold stock — a shop floor, a back room, a second unit's warehouse. Every stock number in Inventory belongs to exactly one location, so the same item can show more than one row: its own quantity at each place you stock it.

1. Open **Locations** from the menu (manager only) to see every location and whether it's active.
2. To add one, tap the **+** button above the list, type its name in the popup and press **Save** — it appears in the list immediately, active by default. A name that's already used is refused.
3. To rename one, tap its row (or Tab to its name and press Enter) to reopen the same popup prefilled with its name, change it and press **Save**.
4. To retire one, tap its row to open the popup and press the trash icon — it drops off the receive/adjust dialog's Location picker so nothing new gets recorded against it, but its history stays intact either way. It's refused only while the location still holds stock or has an active register assigned: clear its stock to zero (or move it to another location first) and unassign or retire its register, then deactivating goes through. A shop must always keep at least one active location; deactivating the last one is refused too, though with a different message than the in-use refusal above. **Activate** (in the same popup) brings a retired location back, and it reappears in the receive/adjust picker immediately.
5. Creating, renaming, activating or deactivating a location only works from the **main till** — on a joined till, any of the four shows a message pointing you back to the main till instead of taking effect locally.
6. **Street address (optional).** Turn on **Settings → Stock → "Record a street address for each location"** (manager, any till; the setting is shop-wide and is saved on the main till) and the location popup gains **Street**, **Postcode** and **City** fields, and the list gains an **Address** column. Leave them blank for a location that needs none. The address is stored with the location and nothing else changes in selling or stock. Shops in Germany can use it to hold the premises address that each location's registration with the tax office asks for; the till stores and shows what you enter and does not check or file it for you. Turning the setting off hides the fields but keeps what you typed.

## Moving stock between locations

There's no separate "transfer" button — move stock by recording two ordinary movements against the same item from the receive/adjust popup on this page: an **adjustment** with a negative quantity at the location you're moving stock out of, and a **stock receipt** (or another adjustment) with a positive quantity, same item, at the location you're moving it into. Recording only one side leaves the two locations' totals out of step with what's physically happened, so do both before moving on.

## If you do not track stock at all

Some shops never count stock — they just want every item to sell, every time. Turn on **Settings → Stock → "Sell items without tracking stock"**. Items then sell even when the till has no stock record for them, and no sale is ever refused for being out of stock. The till also stops predicting which items will run out: no ⚠ running-out chip on the Inventory or Reports page, no days-left or order suggestions, and no low-stock digest in your My shop inbox or by email — your stock quantities stay visible.

A new **cafe or takeaway counter**, **restaurant or bar**, **market stall or pop-up**, or **barber, salon or service** shop starts with it on. If you count stock in such a shop, turn it off. A shop that was set up before this became its starting value keeps the value it has.

Leave it off if you want the till to stop a sale when an item runs out. That is how every other kind of shop starts, and it is why a catalogue imported from a system that did not track stock cannot sell anything until you turn this on.

When you import from a system that records **"Track inventory? No"** for an item, the till does not treat that item's quantity column as a real stock level — the import tells you it did not carry it, rather than inventing an on-hand figure your old system never claimed.

## Stop tracking stock for one item

The setting above is shop-wide. If only a few items should never carry stock — a delivery-only line, a keg you don't count individually — tick **Not stock-tracked** on that item's own entry in the Catalog, instead of turning the shop-wide setting on for everything. That item then sells freely, is skipped by every stock check, and never shows up in Inventory or on a low-stock list, while every other item in your shop keeps being tracked normally.
