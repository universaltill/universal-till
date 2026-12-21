---
id: menu
title: The Menu screen
section: Everyday selling
order: 30
public: true
summary: One screen of big touch tiles that takes you to every part of the till.
routes: [/menu, /settings/menu, /admin]
keywords: [menu, navigation, tiles, administration]
---

# The Menu screen

Tap **☰ Menu** on the sale screen to open a page of big touch tiles — one for each part of the till. Tap a tile to go there; tap **← Back to sale** at the top of the page — or **Till** in the nav rail, available on any page — to get back to selling. Deposit refund opens in place as a small form instead of navigating away. Once the refund is paid out, the form closes and the page shows a green **Deposit refund recorded: <amount>** notice for a few seconds — tap **✕** to dismiss it sooner. The form has no PIN box: a role with the **Cash adjustments** permission (a manager by default) records the refund straight away, and any other role gets a manager-PIN prompt after pressing the button; a wrong amount keeps the form open and explains why, and a wrong PIN keeps the prompt open with a message.

The first tile of the Menu is the cloud tile: a calm green tile that either invites you to start the cloud or shows your plan (see [Start your cloud](/help/start-your-cloud)). It is shown only to people who may open Settings.

## Going back

Every page except the sale screen has a **← Back** button: at the top of the side rail under the logo, or first in the top bar on a phone. It takes you back to the page you came from — Menu → Items → Inventory, then Back, Back returns to Items and then the Menu, whichever way you got there (a Menu tile, the rail, a link on another page). When there is no page to go back to — the till was just started on that page, or you opened it from a bookmark — Back goes one level up instead: an Items section (Catalog, Inventory, …) to **Items**, an Administration page to **Administration**, any other page to the **Menu**, and the Menu to the sale screen. The same button works on the till, a tablet, a phone and in the iPhone app, which has no Back button of its own.

On a phone-sized screen, lists and tables (locations, stock, the audit trail, report tabs and the rest) show as cards, one per row, instead of a grid you would have to scroll sideways: each card shows its first few fields, and **More** on the card shows the rest (**Less** hides them again). A row that needs your attention — an import row with a warning, or one that will be skipped — keeps its status on the card itself, so you never need **More** to see what is wrong.

## Choose which tiles to show

A manager can hide or bring back **any** Menu tile. Under the tiles, tap **Choose which tiles to show** (or open **Settings > Hidden menu tiles**). The page lists every tile on your Menu with its state: **Shown**, **Hidden by you** or **Hidden for your shop type**, and one button, **Hide** or **Show**. Hiding a tile only removes it from the Menu; its page still opens at its own address, and **Show** puts it back. The **Settings** tile is always shown, so there is always a way back to this page. The Administration pages live inside the **Administration** tile, which is one row of the list. The choice is shop-wide: on an additional till it is saved through the main till, and it is refused with a message if the main till cannot be reached. The demo till does not allow it.

## Administration

Set-up tiles you touch once and rarely return to — Country settings, Translations, the fiscal register/device page, Locations and Registers — sit behind one **Administration** tile, below the everyday tiles. Tap it to open a page listing them in three groups: Fiscal, Locations, Localization. On a tablet-width screen or wider this opens as a two-pane screen, the same as **Items**: the grouped list stays down the left and the selected destination's own screen shows on the right, so switching between them never leaves the page. On a phone-width screen the two panes stack, and tapping an entry opens its own full screen instead, the same as before. Each of the six destinations is still its own page with its own address — going to one directly or bookmarking it works exactly as before. Users, Kitchen stations and Bluetooth devices stay outside this tile: you manage those more often than a one-time setup.

## Tiles a layout plugin has hidden

Your **shop type** decides which tiles the Menu leads with: tiles a shop of your kind rarely uses (Tables and Kitchen stations for a retail shop, for example; a cafe or a restaurant leads with Kitchen stations, and a restaurant or bar also with Tables) are tucked away. A quiet line under the tiles says so and links to **Settings → Hidden menu tiles**; it is shown to managers only. Every page is still there at its own address, and the tucked-away tiles never include the fiscal, Journal, Settings, Plugins, Help or Report-an-issue tiles. A shop set up as **Service trade** before shop-type layouts existed keeps its barber layout (no Tables or Kitchen stations, Items reading Services) with no change and no line. After you change the shop type, a strip above the tiles offers **Undo** for 7 days (managers only; see [Choose your shop type](/help/choose-shop-type) and [Settings and Display](/help/display)).

A **layout** plugin can hide tiles a shop does not need — Tables or Kitchen stations, say — and rename or reorder others; every page is still there at its own address. The same plugin can also rename or reorder rows on the **Items** screen's own section list (for example, a "Library" row reading "Services") — but it cannot hide a row there, since that screen has no "bring it back" recovery of its own yet. It can likewise reorder the four buttons in the side rail — Sell, Menu, Inventory, Orders — and rename Inventory or Orders (a barber layout, for example, lists Orders ahead of Inventory); on a kiosk or tablet screen the rail is icon-only, so a rename there reaches the accessible name a screen reader announces, not on-screen text — the rename becomes visible text only once the screen narrows to phone width, where the rail becomes a horizontal bar at the top. It can never hide a rail button, and Sell and Menu can never be renamed, since they are the only way back to the sale screen and to everything else. A layout plugin can also reorder and group the **Settings** screen's own sidebar list (a barber layout, for example, moves Theme to the top and groups Printer with Tills under a "Hardware" heading) — it cannot hide or rename a Settings section yet, and the section itself always stays exactly where it is on the page; only its place in the sidebar list changes. To see what is hidden on the Menu and bring a tile back, open **Settings → Hidden menu tiles**. Each entry names what hid it (a plugin, or your shop type) and has a **Restore tile** button; **Hide again** undoes a restore. That same page also lists any tile a plugin has renamed, given a new icon, moved or regrouped without hiding it, naming what made the change (a plugin or your shop type) and what it replaced. The fiscal, Journal, Settings, Plugins, Help and Report-an-issue tiles can never be hidden by a plugin.
