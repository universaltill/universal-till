---
id: tips
title: Tips & service charge payouts
section: Running the business
order: 211
public: true
summary: Record how tips and service charges are paid out to workers, see what came in against what was paid out, correct or remove payout-only workers, export the records, and, in Türkiye, record a yüzde usulü pool.
keywords: [tips, tronc, service charge, worker allocation, yüzde usulü, tip pooling, tip payout, payout-only worker, payee, tip records]
---

# Tips & service charge payouts

Record how tips and service charges are paid out to workers, see what came in against what was paid out, correct or remove payout-only workers, export the records, and, in Türkiye, record a yüzde usulü pool.

Open **Reports** and tap the **Tips** tab. In a shop in Türkiye, the pool has its own tab, **Yüzde usulü**.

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
- **Suggest tip amounts** — the button above the record form asks
  an installed plugin for per-worker tip amounts for the selected dates
  and lists them. The button is shown only when you have a
  plugin that offers tip suggestions and you have allowed it to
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

  ![The Payout-only workers card on the Tips tab, with Correct name and Remove payee for each worker](img/tips-payees.png)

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

  If the plugin doesn't answer, it shows "No suggestions for this period."
  and you type the amounts as before.
- **A worker's own records** — use the Worker filter to narrow both the
  totals and the payout list to one person, e.g. to show a worker (or show
  them, on request) what's been recorded as paid to them.
- **Export** — download the payout records for a date range (optionally one
  worker) as a CSV file, for handing to a worker, an accountant, or anyone
  else who needs the underlying records rather than just the totals.
- Payout records are kept alongside the shop's other financial records and
  are not deleted early — the same retention as the shop's
  other reports (see [Reports & end of day](/help/reports), "Report retention").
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
  are not deleted early — the same retention as the shop's
  other reports (see [Reports & end of day](/help/reports), "Report retention").
