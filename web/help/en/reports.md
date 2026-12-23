---
id: reports
title: Reports & end of day
section: Running the business
order: 210
public: true
summary: Sales totals by day, department and payment type; best and slow sellers; dead stock; busiest days and hours; margins; tax summary; year-over-year — plus the end-of-day (Z) report for cashing up.
routes: [/reports, /reports/library/print, /journal, /journal/{receipt}, /shifts, /audit]
keywords: [reports library, sales by staff, who did it, by staff, report templates, denomination count, count protocol, coin count, day so far, shift slip, shift close slip, z report, x report, x-report, mid-shift, interim report, x read, end of day, takings, journal, shift, audit, tips, tronc, service charge, worker allocation, yüzde usulü, tip pooling, ask your till, ai, staff breakdown, staff sales, cashier performance, works council, Betriebsrat]
---

# Reports & end of day

Sales totals by day, department and payment type; best and slow sellers; dead stock; busiest days and hours; margins; tax summary; year-over-year — plus the end-of-day (Z) report for cashing up.

## How to use it

1. Open Reports: the row at the top always shows your key numbers for the chosen period (revenue, sales, average sale, tax, discounts, refunds, net, last year) and a low-stock warning. Choose the period with the chips above it — Today, Yesterday, This week or This month; Custom keeps the older controls for a rolling number of days, a whole year, or any other date. The chips follow your business-day start, so after a late close "Today" is still the shift you are trading in. Inside Custom, "Last 24 hours" is the rolling 24 hours up to now, not the business day — use the Today chip for that.
2. Pick a tab below it — Sales trend, Items, Tax, Forecast, Payments & channels, Reports library, Tips, Day-end (EOD), (for a manager/admin) Shrinkage & Loss, or Online channels (once this till has recorded an online order) — and that report loads when you open it.
3. Want to see how the day stands before you close? Tap **Show day so far** in the same tab (see "Day so far" below). Run End of day (in the Day-end tab) when you close: it totals everything **since your last close** — not the calendar day — and can print for your records. A café that closed at 19:19 yesterday and closes at 19:19 today gets every sale in between on today's report, including last night's after-19:19 sales that a calendar-day report would have left stranded; anything rung up after tonight's close belongs to the next one. The close ends on the next full second, so a sale or shift closed in the same second you start the close is still on it. Each close records the exact moment it runs from and to, so you can always see precisely what a report covers: the printed report carries a **Period** line, and the archive list shows the same two moments side by side (from – to, date and time to the minute), in your own local time and your language's date format and digits. Your very first close has no earlier close to start from, so it covers everything up to the moment you closed and shows just that one end timestamp.

**Net** is your sales after refunds, excluding tax: revenue minus refunds, minus the tax on your sales (less the tax given back on refunds). Discounts are already taken off revenue, so they are not taken off again. On the **Day-end (EOD)** list and on the printed end-of-day (Z) report, **NET** is worked out the same way — Sales minus Refunds minus Tax (net) — so the slip adds up from top to bottom. Reports you closed before this change show the same figure.

## Ask your till

The question panel comes from the **AI Assistant** plugin (Plugins → Store),
version 2.0 or later. With it installed and turned on, its panel — **Ask
your till** — appears on Reports below the report's own content, for a
manager. Type a plain question — "What sold best this week?", "How did we do today?" — and
get an answer worked out from your own sales, stock and till-activity
figures.

1. Type your question into the AI Assistant panel and send it.
2. The answer appears in the panel in a few seconds.
3. Ask another question any time — each one is answered on its own, with
   no memory of earlier questions in the conversation.

It only reads a fixed set of figures — daily sales totals, best sellers,
takings by payment method, stock levels, and till activity (logins, voids,
overrides) by staff member — never raw customer data, and it can't change
anything in the till on its own.

If you ask the assistant to change something — add new items to the
catalogue, or correct stock levels — the till first shows you a card with
every change listed (item, what changes, before and after), in the till's
own words. Nothing changes until you press **Confirm changes**; if you
press **Cancel**, nothing is changed. Each change is confirmed every time,
only by the person who asked, and only if your role may make that change
on the catalogue or stock screen yourself (a cashier can't). A card is
valid for five minutes; if the figures changed in the meantime, the till
refuses it and asks you to ask again. An administrator turns this on per
area (catalogue, stock) on the AI Assistant's **Permissions** section, and
every proposal, confirmation and cancellation is kept in the audit trail.

**If the panel doesn't appear**, one of three things is true:

- The AI Assistant plugin isn't installed or turned on — an administrator
  installs it from Plugins → Store and sets it up on
  its settings page. By default it runs entirely on your own hardware
  (self-hosted), so nothing about your sales leaves the premises; choosing
  a hosted provider instead sends the figures needed to answer each
  question to that provider — the plugin's own settings page explains
  exactly what is sent for each choice before you pick one.
- The till has an AI Assistant older than version 2.0 — update it on the
  Plugins page. Older versions used a question box built into the till,
  which has been removed.
- You're signed in as a till operator rather than a manager — Ask your
  till is manager-only, same as the reports it draws on.

If a question can't be answered, the panel says so rather than guessing,
and says why when it can tell: that the AI provider rejected your API key
(check the key on the AI Assistant settings page), that your account with
the provider has no credit left (add credit with the provider), or that it
is busy or limiting requests (try again in a minute). With a hosted
provider (Claude, OpenAI) it also tells you when the till can't reach the
provider (check the internet connection); with your own AI server, it asks
you to check that the server is running. **Identify by camera** names the
same reasons when the provider refuses or can't be reached.

## Report periods

Next to the top row, pick how you want the period worked out:

- **Custom** — the original rolling window (the last 24 hours, or 7/14/30/90 days back from now).
- **Day / Week / Month / Year** — a real calendar period instead of a rolling
  count: Day is one trading day, Week is Monday–Sunday, Month is a calendar
  month, Year is a calendar year. A date picker appears next to the choice so
  you can look at a past period — e.g. pick Month and a date in July to see
  July's numbers, even if today is in August.
- Sales trend, Items, Tax and Payments & channels use
  whichever period is selected, so they always agree with the numbers at the top. Forecast and
  Day-end's archive list don't — they show their own fixed windows regardless
  of the period picker. Online channels also follows the selected period, but its orders are
  separate from the numbers at the top (see Online channels below).

## Online channels

The Online channels tab totals the orders from your web shop and marketplaces (the ones on Online orders) for the period you picked: one row per channel and currency. It appears once this till has recorded an online order; only the main till records them.

- These orders are not till sales. They are not in the figures at the top of Reports, the drawer, the day-end (Z) report or the fiscal journal, and no sales figure on another tab changes because of them. They do lower stock, so stock warnings, Forecast and dead stock can change after a web order.
- Order value is the order totals as the channel reported them, after discounts, with shipping and any tax the channel added. After refunds is the order value minus refunds.
- Refunds are what has been refunded so far on orders placed in the period, whatever day the refund was made: a refund given today on last month's order shows in last month.
- An order cancelled before it was paid is not counted; the tab says how many there were. An order cancelled after it was paid is counted, and its refund takes it back out.
- Amounts stay in each order's own currency and are never added across currencies. When two or more channels sell in the same currency, a Total row adds them up for that currency.

## Business day start

By default a report "day" runs midnight to midnight. If you trade past
midnight — a bar, a late kitchen — that splits one night's takings across
two report days. Set **Business day starts at** (in the Day-end tab,
alongside the automatic end-of-day time) to when your trading day actually
begins, e.g. 06:00, and Day/Week/Month/Year periods line up with your real
trading day instead of the clock.

This shift also applies to Sales trend's busiest-hour chart — a sale made
just after midnight can show under a pre-midnight hour label (e.g. 22:00)
rather than its real clock time, consistent with Day/Week/Month/Year
already counting that sale as part of the previous business day.

## Gift vouchers on the day-end (Z) report

When your shop sells or accepts multi-purpose gift vouchers, the printed
day-end report shows a separate **GIFT VOUCHERS** section: how many vouchers
were issued and redeemed that day, and for how much. Selling a voucher is
recorded as money owed to the voucher's future bearer, not as product
revenue — so the amount appears in the day's overall takings but never in
the per-department or per-tax-rate product figures. Tax on the goods is
recorded when the voucher is later spent, at those goods' own rates, the
same as if the customer had paid cash. The section only prints on days
with voucher activity.

Voiding the sale that sold a voucher cancels the voucher with it, as long
as the voucher is still unused — it disappears from the report and can no
longer be spent. If any part of the voucher has already been spent, the
till refuses to void that sale: sort out the outstanding voucher with the
customer first.

## Cancellations, and who ran the close

The printed day-end (Z) report shows a **VOIDS** section, separate from
Refunds, on any day at least one sale was voided: a cancellation here
means a completed sale that was voided/reversed afterwards (e.g. a
same-day correction), while a refund is a formal return processed
afterward. The two mean different things to an auditor, so they're never
mixed into one figure — voiding a sale already carries no revenue and
never changes the day's Net. The section is absent entirely on a day with
none.

A basket that is cleared with **New sale** before anyone pays — it had at
least one item on it, and it wasn't an open order going back on hold — is
counted too (a cashier needs a manager's PIN to clear a basket that holds
anything with a price; the approver is recorded in the audit log, Reports →
Audit): on a day with at least one, the printed report shows a section
headed **CLEARED BEFORE PAYMENT** with how many baskets were cleared and
what they added up to at the moment they were cleared. On a shop with
several tills, the main till's report includes baskets cleared on every
till, once they have synced. No sale happened, so this never changes Gross,
Net, Refunds or the VOIDS figure. The section is absent on a day with
none.

If the cash drawer was opened without a sale (a "no sale"), the printed
report shows a section headed **NO SALE (DRAWER OPENS)** with
the total number of opens and, for a single day, one line per cashier
("Unattributed" when no cashier was recorded). On a shop with several tills,
the main till's report includes the opens on every till, once they have
synced. No money moved, so this never changes Gross, Net, Refunds, the
VOIDS figure or the cash count. The section is absent on a day with none,
and a report over several days shows the total only. The same figures
appear in that day's detail on the **Day-end (EOD)** tab of Reports.

The report also always prints **Generated by** (who ran the close) — the
person's display name, or "System" for the automatic scheduled close — so
there's a record of who closed the day even without checking the Audit
page. An optional note can currently be attached to a close by whatever
sends the request an `annotation` value; there's no on-screen field for it
yet, so this is mainly useful to an integration or a future till update —
it prints as **Note** immediately under Generated by when present.

## Rows recorded late from other tills

On a shop with several tills, the main till's day-end (Z) report counts every
till's sales, refunds, cleared baskets and drawer opens once they have synced.
Sometimes a row is made on another till before the main till's previous close
but only reaches the main till after it, for example when that till was
offline. That earlier report is already closed and is never changed, so the
row is counted in the next report instead. That report then shows a section
headed **RECORDED LATE FROM OTHER TILLS**. For each till it lists how many
rows came in late, the sales amount, any refunds and cleared baskets with
their amounts, any drawer opens, and when the oldest of them was made. These
figures are **already included in the report's totals**. The section explains
them and adds nothing on top. A till that is no longer in this till's list of
tills is shown as "Other till" followed by a short id. On a report closed
before this section existed, the cleared baskets show as a number only and
the time of the oldest row is shown once for all tills. The section is absent
when nothing arrived late, and on a till's first close. The same figures appear
in that report's detail on the **Day-end (EOD)** tab of Reports. A long
heading or till name wraps onto the next printed line instead of being cut
short; on screen, a till with no late sales leaves the Sales cell blank, and the
Sales column is left out when no till had late sales.

## Article group, article and operator breakdowns

Running End of day for a single day (not a date range) adds three more
breakdowns, on the printed report and on screen in the archived-report list:
**BY ARTICLE GROUP** (revenue by each article's own category — a subcategory
like "Phones" shows on its own line here, rather than rolled up into its
parent department the way the department breakdown does), **BY ARTICLE**
(every article sold that day, not just the best/slowest sellers — shown
collapsed on screen since a busy day can list dozens), and **BY OPERATOR**
(revenue and sale count per cashier). Revenue stays attributed to whichever
cashier actually rang the sale even when a manager approved an override on
it, so the operator breakdown always reflects who was really on the till.

The on-screen article list always shows every article, however many there
are. The **printed** BY ARTICLE section is separately configurable (Day-end
tab, next to the auto-close schedule) since a high-SKU shop can otherwise
print hundreds of extra lines on every close: **Print top N by revenue**
(the default — prints the top 30, or however many you set, followed by a
"+N more" line, so a typical shop's roll is unaffected while a busy one is
bounded), **Print every article** (the previous behavior, unbounded), or
**Don't print** (omits the section from the printed report only).

## Dine in / takeaway breakdown

Running End of day for a single day also adds a **BY ORDER TYPE** breakdown,
on the printed report and on screen in the archived-report list: revenue and
quantity split between **Dine in** and **Takeaway**, matching the labels on
the sale screen's own dine-in/takeaway switch. A sale that mixed both (some
items dine in, some takeaway) splits correctly across the two rows by its
own items, rather than needing a third "mixed" row. Like the article-group/
article/operator breakdowns above it, a row only appears when that mode had
at least one sale — an all-dine-in day shows just the Dine in row, not an
empty Takeaway line.

## Fiscal device (ÖKC) status for Türkiye

Shops on the Turkish market with the fiscal-device plugin active get an
extra **Fiscal device (ÖKC)** block, on the printed day-end report and on
screen in the archived-report list, covering the same window as the rest
of that close: the certified cash register's own maker, serial and Z
report number(s) for the period, its receipt counts by kind (mali fiş, iade fişi,
bilgi fişi, and any other kind it printed), and the till's own count of
tenders taken on the device. A period where the device Z-closed partway
through shows more than one Z number, with a note that the day closed
mid-period. The block ends with a plain match/mismatch line — text and an
icon, never colour alone — so a discrepancy between what the device
recorded and what the till recorded for it is visible without cross-
checking the device's own printed Z report by hand. Every other market's
day-end report is unaffected: this block only ever appears for a Turkish
till with that plugin turned on.

## Payment method and VAT rate together on the day-end (Z) report

The printed day-end report includes a **BY METHOD & VAT RATE** table: the
day's takings broken down by payment method and VAT rate at once — one row
per combination (e.g. cash at 7%, card at 19%), each with its net, tax and
gross amount. This is the grid an accountant posts into bookkeeping
software: which payment method the money arrived through, against which
VAT rate. The rows always add up exactly to the day's per-VAT-rate totals.
When a sale was paid with more than one method, its amounts are split
across those methods in proportion to what each method paid. Tips are not
included here — a tip carries no VAT — so a card row group can total less
than that card's takings line by exactly the day's card tips, and less
still on a day with a card refund (a refund reduces the card takings line
too, so the two stay in step).

## Report retention

Every archived end-of-day report is kept for **10 years** — this is a legal
record, and the "Clear transaction history" reset button in Data management
never touches it. (That button no longer destroys anything at all: it moves
your transaction history into a reset archive, and an archived batch can be
restored from Settings → Data management as long as the till has not traded since the
reset.) Once a report passes its 10-year anniversary, it is
automatically and permanently deleted in the background — there is no
manual step and no confirmation prompt, so export anything you need to keep
longer before then.

A reset archive batch can also be **permanently deleted** from the same
Settings → Data management list, but only once it is old enough: a batch holding real
sales is protected until your shop's country's retention window (set on
the Country settings page) has passed since it was archived — deleting it
earlier is refused, and the message tells you the date it becomes
deletable. A batch with no sales in it at all (nothing was sold yet when
it was reset) deletes right away even if it still holds other test data,
such as till shifts — the protection is specifically about sales records.
This is separate from, and does not change, the 10-year report retention
above.

In Settings → Report Retention, choose where reports are kept:

- **This till only** — no extra setup. Report archives are small (a few KB
  per closed day), so keeping 10 years of them won't fill a modern till's
  disk.
- **Cloud only** / **Till + cloud** — need an active subscription that
  includes cloud backup; without one they are shown but marked "needs an
  active subscription". Each till uploads its own archived reports to your
  shop's cloud account in the background, about every 10 minutes, oldest
  first. With **Cloud only**, a report is removed from the till once the
  cloud has confirmed it; with **Till + cloud**, the till also keeps it for
  the full 10 years.

The till always keeps its most recent end-of-day report, even after the
cloud has it, so the next day-end report continues the Z-number sequence
and starts where the last one ended. Each till keeps and uploads its own
reports: an additional till's reports are stored in the cloud under that
till, separately from the main till's, and the till that made them
removes them by the same setting.

While cloud storage is on, the same card shows how many reports are still
waiting to upload. If the cloud refuses the upload because the
subscription is not active, the card shows "Cloud upload refused" and the
status bar shows **Report upload refused**. Nothing is deleted: reports stay
on the till and upload automatically once the subscription is active again.

If the cloud already holds a report for the same day with different content,
the till keeps its own copy, does not send it again, and the status bar
shows **N reports kept on this till**. If this till is not the shop's main
till but uploads as one, the status bar shows **Reports not uploaded: not the
main till**. To upload them, make this till the main till on
my.universaltill.com (Tills). Do not join this till to another till for
this: joining replaces everything on this till with the other till's data, so
reports not yet uploaded would no longer be on it. Nothing is deleted in
either case, and you can export these reports from the export below. Reports
kept on this till are still counted as waiting to upload in the count above.

The same page shows **how far back your records go** (earliest to latest
archived report, and how many) and an **export** button — pick a date
range and download the matching reports as CSV or JSON, e.g. to hand to an
auditor.

## Reports library

**Reports → Reports library** lists the reports this till can run. They run
on the till's own sales, so they work offline and need no account.

1. Open **Reports**, then the **Reports library** tab.
2. Tap a report. The first one opens on its own.
3. Pick a period: **Today**, **Yesterday**, **This week**, **Last week**,
   **This month**, **Last month**, **Last 7 days** or **Last 30 days**. For
   other dates, set **From** and **To** and tap **Show**. A period can be up to
   366 days.
4. Where a report offers it, **Group by** shows the same figures per staff
   member, day, week or month.

The table ends with a **Total** row. A report the till cannot run yet shows
why instead of opening: **Needs a till update** (it needs a newer till
release) or **Needs plan …** (your plan does not include it).

Each report says where it came from:

- **Built in**: comes with the till release. Built-in reports marked for
  every plan run on the free plan too.
- **Your shop**: a report you made in my. and saved with **Show on my
  tills**. It reaches your tills at their next sync with the cloud.
- **Report store**: a report plugin, installed from **Plugins → Store**
  (category Report), or sent to your shop by Universal Till. A report plugin
  holds only the report's description: no program, no permissions.

**Your shop** and **Report store** reports need the Local Plus plan or above.
If your plan changes, they stay listed as **Needs plan Local Plus** and run
again when the plan is back. Nothing is deleted.

Under the list, **Get more reports** opens the store's reports (for anyone
who may install plugins), and **Reports last updated** says when the till last
received your reports from the cloud. Offline, the till keeps and runs the
reports it already has.

On an additional till, the library shows only the sales rung up on that till.
Run reports on the main till for the whole shop.

### Print a report

Under the table, a report shows the ways it can be printed. Each report says
for itself which ways are allowed, so some show one button, some both, some
none.

- **Print on the receipt printer** prints the report on this till's receipt
  printer: shop name, report name, period, when it was printed and who
  printed it, then the figures. It works offline. A report with more than 100
  rows is not printed on a receipt: choose a shorter period, or use A4.
- **Print on A4** opens the report as a page for an ordinary printer and
  asks the browser to print it.

A print is always the report as it is now, for the period and grouping on
screen. In **Sales by item**, a discount on the whole basket is not split
over its items, and days and weeks are shown in your shop's date format.

### Standard reports

Every till has these reports, on every plan. They are the same reports, with
the same figures, as the ones in your shop's cloud account.

| Report | What it shows |
|---|---|
| **Sales summary** | Sales, number of sales, average sale, refunds, voids and discounted sales for the period. |
| **Sales over time** | Sales per day. **Group by** week, month or weekday. |
| **Sales by hour of day** | When in the day you sell: sales per hour. |
| **Takings by payment method** | Money taken per payment method, with refunds taken off and tips included. |
| **Best-selling items** | Items ranked by units sold. |
| **Sales by item** | What each product or service brought in: its sales value with its refunds taken off, and units sold. **Group by** category, day, week or month. |
| **Units sold by category** | Units sold per category. |
| **Refunds, voids and discounts** | How many of each per day. These are counts, not amounts. |
| **Low stock** | Items with 5 units or fewer on hand, lowest first. |
| **Stock value by category** | Stock on hand valued at the selling price, not at cost. |

Good to know:

- **Sales** in these reports is the total of completed sales including VAT.
  Refunds are counted in their own column and are not taken off the sales
  figure. Takings by payment method does take refunds off.
- The two stock reports show the stock on hand now, so they have no period.
  Items you do not count stock for are left out.
- Weighed items are counted in whole units per day.
- If a period holds too much data for one report, the till asks you to choose
  a shorter period. It never shows part of a report.
- Periods are calendar dates. They do not follow a business day that starts
  after midnight.

### Sales by staff

Shows what each person did, from the staff chosen on each sale line ("who
did it", see [Staff (who did it)](/help/staff)). It is on every plan, and it
is listed once your till has a staff list.

- **Sales**: the person's sale lines minus their refund lines, including VAT,
  after line discounts.
- **Items**: items or services done, sold minus refunded.
- **Lines**: sale lines (refund lines are not counted).
- **Refunds**: the value of the person's refund lines.

Tap a name to see that person's lines for the period: time, receipt (tap it
to open the sale), item, quantity and total. Refunds are marked. The name you
tapped is ticked, and the list is headed with it.

Good to know:

- A refund counts on the day of the refund, under the person on the refunded
  line, even when the sale was on an earlier day.
- Lines where nobody was chosen are not in the table. The line under the
  table gives their number and value; tap **No one chosen** to see them.
- A discount on the whole sale is not split between staff, so the staff
  figures can add up to more than the day's sales.
- A renamed person shows once, under their current name.
- The periods are calendar dates. They do not follow your business-day start.

### BY STAFF on the end-of-day (Z) report

When any line in the close has a staff member, the end-of-day report adds
**BY STAFF** after **BY OPERATOR**: each person with the items they did and
their sales after refunds, and a **No one chosen** row for lines without a
staff member. It is the same count as Sales by staff, over the close-to-close
period. On screen the Day-end (EOD) list also shows each person's refunds.

**BY OPERATOR** is who rang up the sale (the signed-in till user).
**BY STAFF** is who did the work (the staff chosen on the line). BY STAFF is
for information only: it is not added into the report's totals.

## Staff sales in cloud reports

Your cloud reports can show sales for each staff member. This is **off
unless you turn it on**, and only a manager or owner can change it:
open **Settings → More settings → Staff sales in cloud reports** (cashiers do
not see the card), tick **Send sales per staff member to cloud reports**
and tap **Save**. Untick it and save to turn it off again.

- **What is sent.** For each staff member, per day: sales total, number of
  sales, average sale, items per sale, refunds, voids, discounts and
  "No sale" drawer opens. A staff member who only opened the drawer is
  listed too. Staff are identified by their staff ID, never by name.
- **Every till in the shop.** It is one setting for the whole shop. Change
  it on the main till; on an additional till the change is sent to the main
  till, and the card is locked while the main till cannot be reached.
- **When it takes effect.** At the next upload, about every 10 minutes,
  and only while your subscription is active, like other cloud sync.
- **The last 14 days.** Changing the setting also updates the last 14 days
  in your cloud reports at the next upload while your subscription is
  active: turning it on fills in those days, turning it off
  clears the staff figures for them. Staff figures already sent for older
  days stay in the cloud reports.
- **Works council (Germany).** Staff sales figures can show how
  individual staff work. If your business has a works council, it may need
  to agree before you turn this on.
- **Record.** Each change is written to the audit log with who made it.

## Cash adjustments & payouts (Shifts)

The Shifts page's "Cash adjustment / payout" form records anything that
changes the till's expected cash outside of a sale — a float top-up, a
till-count correction, or cash paid out of the drawer. Any adjustment that **removes** cash, whichever type is selected, needs
the **Cash adjustments** permission (Users → Permissions) — a role without it
sees a manager-PIN prompt after pressing **Record**, since it's the same risk
as an unapproved refund (cash leaving the drawer). The prompt names the amount
and the reason; a manager types their PIN there, and that approval counts only
for exactly what the prompt shows. If you change the amount, the reason or the
shift before approving, the till asks again. The same goes for a skim to the
safe when closing a shift. Adding cash (a positive amount, e.g. a float
top-up) never needs either. A bottle-deposit (Pfandrückgabe) payout follows the
same permission: a role with **Cash adjustments** (a manager by default)
records it with no PIN, and any other role sees the same prompt.
Enter the amount removed as a negative number (e.g. "-50" for a 50-unit
payout) — on a touch till with no physical keyboard, tap the on-screen
keyboard's "-" key first. The shift amounts (opening and closing cash, skim, adjustment) can be typed with a dot or a comma before the decimals ("-3.50" or "-3,50").

On a German shop in system-of-record mode, an adjustment that removes cash
— and a Pfandrückgabe payout — also goes through the same TSE check a sale
or a refund does, so it is refused while no TSE is set up or the TSE is
failing. See **Selling** → "German shops: TSE and real sales" for what that
message means and how an owner can grant a temporary override. Adding cash
is never affected.

A bottle-deposit (Pfandrückgabe) payout is recorded against **this till's
own register's** open shift — even when another register's shift is open
at the same time, it never lands on the other drawer. On a shop with more
than one register, the till has to know which register it is first: set
"Cash register for payouts" in Settings → Tills & devices, or the payout is refused with
a message pointing you there.

Opening a new shift shows a register picker too. On a shop with more than
one register it now defaults to this till's own register (set under
Settings → Tills & devices), so opening a shift on the till you're standing at
normally needs no picking — you can still choose a different register
from the list for the rare case a shift needs opening on one.

## X report (mid-shift read)

The **X report** shows where the open shift stands right now, without closing anything: the shift's sales, returns, tax, voided sales, baskets cleared before payment, payments by method, the cash in the drawer, no-sale drawer opens, and the first and last receipt — from when the shift opened until the moment you ask. It is for one register at a time.

The **Net** line is sales minus returns minus tax; the **Net** column under payments is what each payment method took in minus what it paid back.

It is not an end-of-day (Z) report. Nothing is closed or reset, it does not change the end-of-day report or its numbering, and it is not stored or exported.

1. Open **Menu → Shifts**. The **X report** section is in the Current Shift card.
2. Tap **Show X report**. The figures appear under the button, with the time they are "as of". Tap the button again to read fresh figures.
3. Tap **Hide X report** to clear the figures from the screen — do this before you step away from a till customers can see.

If more than one register has an open shift, pick the register first; it starts on this till's own register. Who can see it: roles with the **Reports** permission. For any other role the till asks for a manager PIN in the same dialog it uses for other approvals; with sign-in turned off there is no PIN. Viewing it leaves no audit entry.

The **Expected** line in the cash section is the same figure the shift close counts your drawer against at that moment: opening cash, plus cash sales, plus cash tips held in the drawer, plus adjustments and payouts. Managers can also reach this page from the link at the top of Reports → Day-end (EOD).

**Printing it.** With the figures shown, tap **Print X report**. The till reads the shift again at that moment and prints those figures, so the paper can be newer than the screen. It needs a receipt printer set up under Settings → Receipt printer; without one, or if the printer does not answer, a red "Print failed" message next to the button tells you to check the printer under Settings → Receipt printer and tap Print X report again; nothing is recorded. The printout is titled "X REPORT" and says it is not a day close: it has no end-of-day number and does not open the cash drawer. The same permission or manager PIN applies as for viewing, and the PIN is asked again for printing. Unlike viewing, printing leaves an audit entry (who printed it, and who approved).

## Day so far (X report for the whole till)

The **day so far** report shows what the next end-of-day (Z) report would contain if you ran it right now: every sale, return, void, cleared basket and no-sale on every register since your last day close, with the same layout as the end-of-day report, including the VAT-rate breakdown. It is for the whole till, not one register; for one register's open shift use the X report on Shifts above.

It is not a day close. Nothing is closed, reset or archived, it has no end-of-day number, it takes no fiscal-device action and it does not open the cash drawer. Your next end-of-day report covers exactly the same period as if you had never looked, and the day-so-far report is never archived and is not part of the end-of-day or report exports. Only printing it leaves an audit entry (who, when, the number of sales and the sales total after refunds), and that entry appears in the audit log export. The printed report is titled "X REPORT - DAY SO FAR" and says it is not a day close.

1. Open **Reports → Day-end (EOD)**. The **Day so far (X report)** section is above Run End of day.
2. Tap **Show day so far**. The report appears as it would print, with the time the figures are "as of" and the moment of the last day close they start from (or a note that this till has no day close yet). Tap the button again to read fresh figures. If nothing has been sold since the last close you see a note saying so.
3. Tap **Print day so far** to print it. The till reads the figures again at that moment, so the paper can be newer than the screen. It needs a receipt printer set up under Settings → Receipt printer; without one, or if the printer does not answer, a red "Print failed" message next to the button tells you to check the printer and tap Print day so far again, and nothing is recorded.
4. Tap **Hide day so far** to clear the figures from the screen before you step away from a till customers can see.

**Card payment fees.** When the cloud has the day's settlement figures from your card payment provider, one extra line appears under the paper: **Card payment fees** (or the name your card plugin gives it) and the amount the provider reported for the day. The till only shows that figure; it does not work it out. The line is on screen only: it is not on the printout, the end-of-day report or the receipt. With cash, a provider that sends no settlement figures, your own provider key, no settlement figures yet, or no connection, no line appears and nothing else changes.

Who can use it: the section is shown to roles with Reports access. Roles with the **End-of-day reports** permission use it directly; a role with Reports access but without that permission is asked for a manager PIN in the same dialog the till uses for other approvals, for viewing and again for printing. Roles without Reports access do not see the Day-end tab; with sign-in turned off there is no PIN. Viewing leaves no audit entry; printing does (who printed it, and who approved). Checkout is never held up while you look, and it works with no internet connection.

## Counting the drawer at close: skim & new float

The opening cash for a new shift is **carried over automatically** from
the register's last close — whatever the previous close left in the
drawer is pre-filled, so you confirm it rather than re-type it. You can
still edit the figure if the drawer was corrected in between; whatever
you submit is what's recorded.

The expected cash you count against is the opening float plus cash sales,
minus cash refunds, plus cash tips, plus pay-ins, minus pay-outs. A refund
paid out in cash counts on the shift and register it was paid from, even
when the original sale was on an earlier shift. Card refunds don't change it.

Only sales completed on the shift's own register count, from the moment the
shift was opened until it is closed. A sale made earlier the same day,
before the shift opened, never counts towards that shift's expected cash,
whichever way the till recorded the opening time.

When you close a shift, count the drawer and enter the counted cash as
before. Two optional extras join it:

- **Skim to safe** — the amount you move from the drawer to the safe as
  part of the close. The counted cash minus the skim becomes the drawer's
  **new float**, which is what the next shift on that register opens with.
  A skim can't exceed the counted cash, and it never changes the expected
  figure — the variance always compares your count against takings
  *before* the skim, so moving money to the safe can't hide a shortage.
  An optional reason can be recorded with it. A role without the **Cash
  adjustments** permission sees a manager-PIN prompt after pressing **Close
  shift** when a skim is entered; it names the counted cash and the skim, and
  the shift closes only once a manager approves exactly those figures. A close
  with no skim never asks.
- **Denomination count** — an optional per-denomination count (how many
  of each coin and note) stored with the close as a count protocol, for
  shops that want the till count documented piece by piece. Leave it
  empty to skip it entirely.

**Seeing the count again.** Each closed shift in the Shifts **History**
table has a **Show count** button. It opens a panel below the table with
each coin and note counted, how many, the amount, the **Total of the
count**, and the **Counted** figure you entered at close. If the two
differ, a short note says so; it is information, not an error. A shift
closed without a denomination count says so instead. Anyone who can open
Shifts can see it, and it needs no manager PIN: the Counted figure is
already in the history. Viewing it changes nothing and leaves no audit
entry. Tap **Hide** to close the panel.

While a shift is open, the **Current Shift** card on the Shifts page
shows how often the cash drawer was opened without a sale ("no sale") on
that shift's register since it opened. From the first one it also lists
one line per cashier ("Unattributed" when no cashier was recorded). The
message shown after you close the shift adds the same total on its own
line. No money moved, so neither ever changes the expected cash, the
variance, the skim or the new float. The card shows 0 until the drawer is
opened without a sale. The per-cashier list appears from the first one.
The close message mentions it only when there was at least one.

### Printing a shift slip

After you close a shift, the confirmation message has a **Print shift slip**
button. It prints a slip titled **SHIFT CLOSE** on the receipt printer: the
register, the cashier, when the shift was opened and closed, the shift's
sales, payments, voids and cash (the same figures as the X report, up to the
moment of the close), and then the drawer count: **Expected**, **Counted**,
**Variance**, **Skim to safe** (only when you skimmed) and **New float**.

It is not a day close: it has no end-of-day number, it does not open the cash
drawer and it changes nothing — the shift, the Z report and your exports stay
as they were. You can print it again from the same message; each print leaves
an entry in the audit log.

Later, open **Shifts** and find the shift under **History** (the last 20
shifts). Every closed row has a **Print slip** button that prints that shift's
slip again; an open shift has none. A slip printed from **History** has an extra
**Reprinted** line with the date and time, so it is not mistaken for a second
count. The result appears next to that row, and the audit log marks the entry
as a reprint.

Printing needs the **Reports** permission; without it the till asks for a
manager's PIN (with sign-in off, no PIN is asked). If the receipt printer is
off or does not answer, you see "Print failed" next to the button and nothing
is recorded.

## Cash reconciliation on the day-end report

The printed end-of-day (Z) report gains a **CASH RECONCILIATION**
section on any day at least one shift was closed: opening float, cash
sales, tips held out (only printed on a day that actually has a cash
tip), pay-ins, pay-outs, calculated (what should be in the drawers),
counted (what was in them), variance, skim to safe, and the new float
carried to the next day. Cash sales counts every payment method of the
cash type, not only the built-in Cash button, and excludes any cash tip the same way
tips are already held out of revenue elsewhere on the report — that is
why the "Tips held out" line sits between cash sales and pay-ins:
opening float + cash sales + tips held out + pay-ins + pay-outs together
equal calculated, so the section's own figures still add up once cash
tipping is in use, not just on an ordinary no-tip day. Skim to safe is
entered as part of closing the shift, after calculated is already fixed
for the day, which is why it is listed below variance rather than folded
into that sum. A non-zero variance is flagged with
`!!` on the printout, and the Day-end tab marks that day's row with a
warning tag so a discrepancy is visible on screen without reprinting
each period. A day with no closed shift still produces a complete
report — the section is simply absent, and running End of day is never
blocked on closing a shift.

The Payments & channels tab on Reports shows a **Cash adjustments by
reason** breakdown for the selected period — e.g. a total for
"Pfandrückgabe" across every payout in that window — so you can see a
figure like "total bottle deposits paid out this week" without opening
the Audit page. It only appears once there's at least one adjustment in
the period.

## Shrinkage & Loss (void/comp/waste)

Removing a basket line before it's paid for (tap its ✕ on the sale screen)
now records **why** whenever the line was worth anything. The sheet "Why is
this line being removed?" shows three buttons, each with an icon, its name
and a one-line hint:

- **Void** (the rotate-back arrow): the line was rung up by mistake or the
  order changed. The item was never sold.
- **Comp** (the gift): short for "complimentary" — the item was given to
  the customer free of charge as a goodwill gesture, so it is not charged.
- **Waste** (the bin): the item was spoiled, dropped or a kitchen mistake,
  so it never reached a customer.

None of the three charges the customer. **Comp** and **Waste** also take the
removed quantity out of stock (one stock movement per removal, at the stock
location of the till you are on, recorded under the reason comp or waste); **Void** never changes stock, because nothing left the shop. On an
additional till the removal also reaches the main till's stock, the same way
its sales do, once the two tills are in touch. An
item that is not stock-tracked, or a line that is not a catalogue item, only
gets the report row. If your shop does not allow negative stock, the stock
goes down to zero at most; the removal itself is never refused. The choice
also decides which row the removal is counted under in the Shrinkage & Loss
report. A manager or admin can pick a reason
directly; a cashier is asked for a manager's PIN first, unless their
role holds the Void, comp & waste permission. A free/$0 promotional line skips this
entirely — there's no loss to categorize. This is separate from a
refund: a refund returns money on a sale that already completed, while
this covers only what never got that far.

The **Shrinkage & Loss** tab (visible to a manager or admin) totals these
removals for the selected period — value and count broken down by Void,
Comp and Waste — plus a top-items table showing which products account
for the most shrinkage value, so a pattern (one item dropped constantly,
one line comped every shift) is visible without digging through the
audit log.

Settings → Data management → **Clear transaction history** moves these records into
the reset archive together with the sales, so voids, comps and waste rung
up while you were training before going live leave this report too.
Restoring that archive brings them back, as long as no void, comp or
waste has been recorded since the reset either. While a batch is archived, an
item it mentions is still kept by **Catalog cleanup** and **Remove sample
data**; once you delete the batch permanently, those tools can remove it.

## Seeing every till's sales (Journal)

The Journal page (the receipts/sync list, off the sale screen) shows every
till's sales by default, newest first, with the till that took each order
shown in its own column — so one machine can review the whole shop's
takings without walking to each register. Switch it to "This till" to see
only this machine's own sales instead.

Use the filter row above the list:

- **Till** — "All tills" (the default) shows every till's sales, newest
  first; "This till" narrows the list to only this machine's own local
  sales; or pick one specific till by name to see just its sales.
- **Day** — pick a date to narrow the list to that calendar day; leave it
  blank to see the most recent sales regardless of day.

When any till other than "This till" is enrolled, a line under the filters
shows each enrolled till's name and when it was last in contact with this
machine ("last contact from *till*: *time*") — a till that's pinging fine
can still have a failed sales sync underneath, so this is a network-contact
signal, not proof its sales have actually arrived; useful for spotting a
till that's fallen behind, not a substitute for reconciling totals. A till
shows "—" here if it's never been in contact, or (on a replica) because
its contact time isn't shared down from the main till.

Only a shop's main till accumulates other tills' sales — a replica till
only ever has its own local sales to journal, whatever till filter is
picked, because a replica only ever pushes its own sales one-way up to the
main till and never receives siblings' sales back down. Picking "All tills"
or a specific other till on a replica shows a message explaining that
cross-till sales are only available on the shop's main till, instead of
a table that's quietly empty with nothing to explain why.

### Refunds in the Journal

A refund shows as its own row, with a minus amount and a line "Refund of #…" linking to the sale it paid back. That sale carries a chip: **Refunded** when all of it has been paid back, or **Partly refunded** with how much of the sale has been paid back so far. **Refund pending** means a card refund was sent but the payment service has not confirmed it yet; it never shows as Refunded until that is settled. Do not start a new refund for that sale; the till refuses one until this refund is settled. Open the refund screen for it and tap **Refund** again to settle it; if it still shows as pending after the till restarts, ask a manager to check it under Settings → Payments → Payments needing attention. The minus sign is only how the Journal list shows a refund; a receipt's detail page, receipts, reports and exports show the refund amount as a positive figure, and the detail page marks it with a Refund label. Open a receipt to see the same chip and amounts on its detail page.

## The audit log

The Audit trail page keeps a record of who did what, across the whole
shop — logins, voided sales, stock overrides, PIN/manager overrides,
settings changes, invoices and credit notes issued, and exports taken —
not something scoped to one till or one shift. Reach for it when a report
number looks wrong and you need to see the actions behind it, or a
manager needs to check who did something and when.

1. Press **📜 Audit trail** — it's below the top figures on Reports,
   visible to a manager. The list shows every entry, newest first: when,
   who did it (or **System** for something the till did on its own, e.g.
   a scheduled automatic close), what it was done to, the action, and its
   details.
2. Narrow it with the filters above the list — entity type, who (actor),
   a free-text match on the action, and a from/to date range — then
   **Filter**. **Clear** removes every filter and shows everything again.
3. Use **Previous**/**Next** to page through — the list shows 50 entries
   at a time.
4. **Export CSV** downloads the currently-filtered entries as a CSV, for
   handing to an accountant or auditor. A very large export is capped and
   clearly marked **TRUNCATED** in the file (with a note of how many rows
   it kept) rather than silently dropping older rows without saying so —
   narrow the date range if you need those too.

An empty list (no entries match the current filters) shows a plain
message rather than a blank table — try widening the date range or
clearing a filter.

## Worker tip and service-charge payouts (Tips tab)

The **Tips** tab records how tips and service charges are paid out to
workers, and reports on it — one part of the record-keeping the UK
Employment (Allocation of Tips) Act 2023 asks employers to keep. It records
what a manager tells it: the software does not detect or move any money on
its own.

- **Received vs allocated** — two totals for the selected period: what came
  in (tips on completed sales, or service charge once that's collected) and
  what's been recorded as paid out to a worker. They run on different
  clocks — money received today might not be paid out until a later shift —
  so the two figures not matching on a short window is normal, not a
  problem by itself; check over a window wide enough to cover both.
- **Recording a payout** — a manager (Worker payouts permission) picks the
  worker, the date the money was actually paid, tip or service charge, the
  amount, and an optional note, then submits. The date can't be in the
  future — this records a payment that already happened. The worker list
  shows active till users and payout-only workers; the till's built-in
  system and kiosk logins and deactivated users are not offered, and a
  payout naming one is refused. Their past payouts stay in the records and
  in the Worker filter. The Worker filter lists a payout-only worker only after
  a payout on this till names them.
- **Suggest from staff logbook** — the button above the record form asks
  an installed plugin for per-worker tip amounts for the selected dates
  (for example from its own staff logbook) and lists them. It needs a
  plugin that offers tip suggestions and that you have allowed to
  "suggest tip amounts" (a permission you grant to that plugin). **Use** only fills the form for that worker: nothing is
  recorded until you check the amount, edit it if needed, and press
  Record payout yourself. Names the plugin can't match to a till login are
  listed with **Create payee and use**: after you confirm, the till makes a
  payout-only worker for that name (it cannot sign in and has no
  permissions; it only appears in this payout list and the records) and
  fills the form with it. The same name always reuses the same worker, and the
  till tells you when it reused one, so if you meant a different person with
  the same name, add a word to the name to tell them apart. A name that a till
  user already has is refused: pick that user in the worker list instead. If an
  older till login already holds this name as its sign-in name, the till says
  so: add a word to the name, for example a surname initial. Only the name is
  stored for a payout-only worker (no address, bank or tax detail);
  keep it to the name. The name stays with the tip records; the till's audit
  log never stores it. On a till that follows a main till, Create payee works
  while the main till is reachable: the payee is created on the main till and
  reaches the other tills by itself. If the main till can't be reached, the till
  says so and saves nothing; try again when it is back. A payee that a payout
  on that till names is never deleted by that sync (it is kept there, see
  below). **Tell your staff** that their name and
  tip amounts are recorded on the till, and use the Worker filter and the CSV
  export to answer a worker who asks for their tip record. In Germany, involve
  the works council, where there is one, before recording tips per person.
  The Create payee dialog says that a payee with the same name is reused.
  **Payout-only workers** (a card on this tab, for people with the User
  management permission) lists them.

  ![The Payout-only workers card on the Tips tab, with Correct name and Remove payee for each worker](img/reports-payees.png)

  On the main till (or a single till),
  **Correct name** fixes a misspelling (every past payout stays with the same
  worker; a name another payout-only worker or a till user already has is
  refused; the field starts with the current name, so change it and press
  **Correct name**) and **Remove payee** deletes a worker that no payout on
  this till names. If payouts on this till name the worker, the payouts stay and the name
  becomes "Former worker" plus a short code. Payouts are recorded per till, so
  the main till only knows its own: a till that has paid the worker keeps its
  own payout record. After the main till removes the worker, that till shows it
  in this card as a row it keeps, not offered for new payouts, with only
  **Remove payee**; press it there to replace the name on that till too. A till
  that follows a main till never corrects a name and removes only such a kept
  row. On another till, a worker you removed on the main till shows here only if
  that till's own payouts name them. A removed worker is not offered in the payout form, and a payout that
  names one (for example from a page opened before the removal) is refused:
  reload and pick the worker again. Neither action records a name in the audit
  log. After a till joins a main till, a payout-only worker it already had also
  shows as a kept row; it is not offered for new payouts, so each name appears
  once in the payout form. To pay that person from now on, create the worker
  on the main till first.

  **How long to keep the name (guide figures, not legal advice).** The dialog
  for a worker that payouts name warns that your country's law may require you
  to keep the name with the tip records; in Great Britain (England, Wales, Scotland) that is three years, counted from
  when the tip was paid (Employment Rights Act 1996 s.27J). Removing it early is your decision;
  ask your adviser if unsure. The other figures are guides only:

  | Country | Guide figure |
  |---|---|
  | Great Britain (England, Wales, Scotland) | 3 years, counted from when the tip was paid |
  | Germany | 8 years for booking vouchers, 10 years for books and records (section 147(3) AO, by document class) |
  | Pay records, Turkiye, Northern Ireland | Ask your adviser |
  | Any other country | 6 years: the product's default guide, not a statement of that country's law |

  With no such plugin (or one that
  doesn't answer) it shows "No suggestions for this period." and you type
  the amounts as before.
- **A worker's own records** — use the Worker filter to narrow both the
  totals and the payout list to one person, e.g. to show a worker (or show
  them, on request) what's been recorded as paid to them.
- **Export** — download the payout records for a date range (optionally one
  worker) as a CSV file, for handing to a worker, an accountant, or anyone
  else who needs the underlying records rather than just the totals.
- Payout records are kept alongside the shop's other financial records and
  are not deleted early — the same retention as everything else on this
  page (see Report retention above).
- **On the printed Day-end (Z) report** — the report also prints a short
  tips-by-payment-method line (e.g. "4x Card £3.20") for any day with at
  least one payment that recorded a tip — most often a card payment
  where the terminal's own tip prompt was used. This is held separately
  from the day's sales totals, not counted as revenue. The same total
  also shows in a **Tips** column on the Day-end tab's on-screen list, next
  to Sales and Net, so a manager can see it without printing or
  downloading a report. It can read
  differently from "Received" above: the Z-report line counts every
  tipped payment regardless of who the tip belongs to, while "Received"
  only counts tips recorded for the employee (the default) — the two are
  expected to differ once a tip is recorded for the business instead.

## Yüzde usulü pool distribution (Türkiye)

The **Yüzde usulü** tab is for shops in Türkiye that operate a *yüzde
usulü* pool (İş Kanunu 4857 art. 51): a percentage collected and shared
out among staff. It appears only when the shop's country is set to
Türkiye. Like the Tips tab, it records what a manager tells it — the
software does not detect, calculate or move any money on its own, and it
does not decide whether your shop runs a pool or at what percentage.

- **No line on the customer's bill** — a Türkiye service-charge line is
  not something this till will add to a bill, so a pool collection is
  recorded separately, by a manager, and never appears on a receipt.
- **Recording a collection** — a manager (Worker payouts permission) picks
  the date the money was collected, the amount, and an optional basis note
  describing how the pool is meant to be shared ("kitchen 30% / floor
  70%"), then submits. The date can't be in the future — this records
  money already taken.
- **Recording a distribution** — pick the collection the money is coming
  out of, the worker, the date it was actually paid, the amount and an
  optional note. Each distribution is one worker's share of one
  collection, so a pool paid to four people is four records.
- **Collected vs distributed** — two totals for the selected period: what
  was collected into the pool, and what has been recorded as paid out of
  it to named workers. These are two separate records, so they can differ
  — a pool collected today and paid out at the end of the week reads as
  collected-but-not-yet-distributed until those payouts are recorded. A
  difference is not by itself a problem; check over a window wide enough
  to cover both.
- **A worker's own records** — use the Worker filter to narrow the
  distributions list to one person, e.g. to show them what has been
  recorded as paid to them.
- **Export** — the same CSV export as the Tips tab, which includes pool
  distributions alongside tip and service-charge records, for handing to a
  worker, an accountant, or anyone else who needs the underlying records.
- Pool records are kept alongside the shop's other financial records and
  are not deleted early — the same retention as everything else on this
  page (see Report retention above).

## Reconciling a card payment (receipt detail)

Opening a receipt from the Journal shows its full payment detail and a
button to print that receipt again — **Print receipt** — for a customer
without theirs, a faded slip, or a second copy for a delivery driver (see
[Receipts & printing](/help/printing) if the reprint itself fails); this is
also where a card payment gets reconciled after the fact, days after the sale.
When a payment was taken on a card-present terminal, its payment row shows
the masked card number and approval code (the same reconciliation line the
printed receipt showed at the moment of tender), plus the terminal and
trace ID for matching it against the terminal's own settlement report.
These fields only appear once a payment method actually records them —
today's built-in payment methods (cash, card plugins, QR pay) don't, so
existing receipts are unaffected.

A sale that sold a gift voucher lists each voucher as its own line: its
number, who it is for, and whether it can be spent on any purchase or a
specific item. An any-purchase voucher is not part of the subtotal (it is
money owed, not revenue), so the totals show it on its own **Vouchers
issued** row and add up to what the customer paid. A payment made with a
voucher shows the voucher's number under the payment. Managers can tap the
number to open the voucher's own page (see [Gift vouchers](/help/vouchers)).
