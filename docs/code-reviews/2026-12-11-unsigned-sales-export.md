# Review: unsigned-sales export, outage log and optional send (2026-12-11)

Branch `feat/unsigned-sales-export`. Owner decision 2026-12-11: export the
sales that were NOT signed because the signer was unreachable or switched
off, and add an automatic send whose recipient is not known yet. ADR-0056
(never sign late) and ADR-0040 (describe what the software does) stay.

## What shipped

- **List and export.** `/ui/fiscal/unsigned-sales` (manager, `settings`
  action; Menu > Administration > Unsigned sales, inside the Fiscal group of
  /admin). Date filter, 50 rows a page with a keyset cursor, download as CSV
  (UTF-8 BOM, text cells defused against formulas) or JSON
  (`unsigned_sales.v1`, snake_case, ISO-8601, amounts as integer minor units
  plus currency). The export streams in DB pages of at most 500 rows
  (`data.UnsignedSalesMaxPage`); it never loads the range in memory. Every
  export is audited (`unsigned_sales_export`: who, format, range, row count).
  Columns, in order: `sale_id, receipt_no, sold_at, total_minor, currency,
  reason_code, reason, outage_id, exported_at, sent_at`. No customer data and
  no card data.
- **What counts as unsigned.** A completed sale with the
  `unsigned_fiscal_signing` marker (outage, breaker, owner switch, known
  offline) and no historical `fiscal_signing_resolved` row. A signer's own
  refusal (`unsigned_fiscal_cannot_sign`) is a different case and is not
  listed. The marker is only read, never written or changed.
- **Outage log.** Migration 148 `fiscal_signing_outages` (started, ended,
  cause, count). Opened when the breaker opens or the owner switches signing
  off; closed when the probe closes the breaker or the owner switches it on
  (a switch that is still off keeps the outage open). A sale is tied to an
  outage by time, so the stored sale is untouched.
- **Send, behind `UNSIGNED_SALES_SEND_ENABLED` (default off).**
  `internal/unsignedsales`: `UnsignedSalesSink.Send(ctx, Batch) error`, an
  `HTTPSink` stub (POST JSON, `Idempotency-Key` = batch id, 2xx only is
  success, no redirects, verified TLS, 10 s timeout, a dialer that refuses
  loopback/link-local/private/CGNAT addresses before connecting unless the
  till runs with `UT_DEV_MODE=true`, a runtime setting, not a build tag), and a `TestSink`. Settings (per till): `fiscal.unsigned_send.mode`
  (`off` default, `manual`, `auto`), `fiscal.unsigned_send.destination`
  (empty default), `fiscal.unsigned_send.confirmed_host`. With no
  destination nothing is ever sent and the page says "No destination set
  yet". Enabling shows the host first and needs a `hx-confirm` with the verb
  "Turn sending on"; the audit row holds mode and host only. Outbox table
  `unsigned_sales_dispatch` (queue bounded at 5000, 200 sales a batch, 8
  attempts, back-off 1 min doubling to 1 h, same batch id and same sales on
  every retry, marked sent only on a 2xx, "Send now" gives a fresh set of
  attempts). The worker is its own goroutine; it holds no DB transaction
  while a send waits, so a sale never waits on it.
- Help: a section in `web/help/en/hardware-tse.md` (route claimed there).
  English strings only (`settings.fiscal_unsigned.*`, with metadata).

## Before turning sending on in any shop

The recipient and the format are **not known**. `unsigned_sales.v1` is our
own list, not an authority's format, and nothing here says who may receive it.
The recipient, endpoint and format must be confirmed in writing (by the
signing provider or reseller) before the feature switch is set in any shop.
Until then the default (switch off, mode off, no destination) sends nothing.

## Tests (names are the expected values)

Export rows and columns exactly, CSV BOM and injection (`'=`, `'+`), JSON
shape (exact string), page bound and cursor walk (500 + 7 rows across a page
boundary, no duplicate), cashier 403 on page and export with no audit row,
manager audit payload, nothing sent with an empty destination / mode off /
switch off, retry with back-off window, same batch id across retries, bounded
retries and "Send now", SSRF refusals (validation and dialer), TLS verified,
2xx only, enabling needs the confirmed host, auto mode with a hanging sink
does not block a sale, outage opened and closed by the breaker and by the
owner switch, settings per-till, demo denial.

Revert checks (the test fails without the code, passes with it): defusing
cells in `CSVSafe` (CSV test fails with the raw `=` cell) and the empty
destination check in `Sender.Run` (nothing-sent test fails, one batch sent).

## Findings and open points

| # | Sev | Point | State |
|---|-----|-------|-------|
| 1 | medium | The recipient and format of a send are unknown; the feature must stay off until confirmed in writing. | open: owner |
| 2 | low | An outage left open by a restart of the till (breaker state is in memory) stays open in the log until the next close. | open: follow-up |
| 3 | low | Settings are per till; each till that holds unsigned sales needs its own destination. | accepted |
| 4 | low | No Weblate translations in this PR (ADR-0160); English only. | by design |
| 5 | info | Screenshots: no screen in the docs-shots set changes (the new tile appears only with the provider flag or an existing unsigned sale); the surface record and the `hardware-tse` topic hash were refreshed, no PNG regenerated, not verified in a browser. | noted |

## Independent review (Opus, driven run): CHANGES REQUESTED, and the fixes

| # | Sev | Finding | State |
|---|-----|---------|-------|
| 1 | high | A batch whose sale was voided read back empty through the "still unsigned" filter, so the dead batch was picked first forever; a partly emptied batch was retried under the same key with another set. | fixed |
| 2 | med | The confirm form `hx-post`ed with no target, so the redirected full page was swapped inside the form. | fixed |
| 3 | med | No same-origin check on the state-changing posts; the confirm step could be skipped by posting the host. | fixed |
| 4 | decision | Sales a reconcile confirmed signed must not be listed or sent as unsigned. | fixed |
| 5 | med | Saving with an empty destination field wiped the stored destination. | fixed |
| 6 | med | The no-redirect rule was not tested through the sink's own client. | fixed |
| 7 | med | Wide tables overflowed on a small screen. | fixed |
| 8 | med | Times shown in UTC, filter by UTC day, raw outage UUID. | fixed |
| 9 | low | `exported_at` was stamped after the rows were written. | fixed, documented |
| 10 | low | The hanging-sink test slept instead of waiting for the sink. | fixed |
| 11 | low | Wording said "dev build" for what is the runtime `UT_DEV_MODE=true`. | fixed (wording) |
| 12 | low | `reason` was cut by bytes. | fixed |
| 13 | med | A refused destination showed the generic error page and lost the input. | fixed |
| 14 | low | An outage left open by a restart stayed open. | fixed (cheap path) |
| 15 | info | Voided sales are not listed. | kept, documented |

What changed, per finding:

1. A batch's sale ids are bound when the batch is created (`batch_id` on each
   row) and read back by `batch_id` alone, with no status or resolved filter.
   A sale voided or reconciled after it was batched stays in that batch's
   payload (it was unsigned when batched), so the same idempotency key always
   carries the same set. A batch whose sales no longer exist is closed (rows
   deleted) and the next batch is tried. Tests: a voided sale `a` in a failed
   batch does not stop `c` being claimed in a new batch, and the retry of `a`
   carries the original set under the same key; a batch with no sales left is
   skipped. Revert check: adding `s.status = 'completed'` back to the batch
   read makes the first test fail; restored, it passes.
2. The confirm form is a plain boosted post with `hx-confirm` and
   `data-confirm-ok="Turn sending on"`, no `hx-post`. A test posts with the
   `HX-Request` and `HX-Boosted` headers and requires a 303, and checks the form
   has no `hx-post`. There is no browser (Playwright) run in this change.
3. `sameOriginRequest` guards `send-settings` and `send-now` (cross-site
   Origin, `Sec-Fetch-Site: cross-site` and `same-site` are refused with 403).
   The confirm step issues a one-use, 10-minute token bound to the exact host
   (stored per till); a posted host, a made-up token, a token for another host,
   or a reused token only shows the confirm step again. Revert check: making
   `sameOrigin` always pass fails the cross-site test, and making the token
   check always pass fails the token test; both restored.
4. `fiscal_signing_reconciled` joins `fiscal_signing_resolved` in the exclusion
   of the list, count, export and outbox queue. A line under the list says how
   many sales were confirmed signed afterwards (`settings.fiscal_unsigned.afterwards`).
5. An empty destination field keeps the stored one (never shown back); a
   **Clear destination** button clears it and the confirmed host.
6. The sink's own client is tested against a redirecting TLS server (trusting
   only its certificate): a 307 is `http_307` and the target is never reached.
   Revert check: removing `CheckRedirect` makes the test fail.
7. Both tables sit in an `overflow-x: auto` container.
8. Times use the shop's local time (`datetime`), and the date filter and the
   counts use `sales.local_date`, like the reports. The export's `sold_at` stays
   UTC ISO-8601 and `unsigned_sales.v1` is unchanged. An outage is shown as
   "Outage since <time>" instead of its id (the id stays in the export).
9. `exported_at` is stamped before a page of rows is written and means "first
   included in a download that started". Documented in the help topic. The
   `unsigned_sales.v1` columns are unchanged.
10. The sink signals entry to `Send` on a channel and the test waits for it.
11. The loopback/private allowance is the runtime `UT_DEV_MODE=true`, not a
    build tag; comments and this record say so exactly. Not tied to
    `devplugins` (not done).
12. The reason is cut at 200 characters, never mid-character (test with a
    multi-byte reason).
13. A refused destination or mode re-renders the page with a 400, an inline
    error and the manager's input kept.
14. At boot an outage left open is closed unless the owner's switch is off.
15. Voided sales stay excluded from the list; a voided sale already in a batch
    stays in that batch (see 1). Both are in the help topic.

## Second independent review (CHANGES REQUESTED) and fixes

| # | Sev | Finding | Fix |
|---|-----|---------|-----|
| 1 | HIGH | New batch built from dispatch rows only: a sale voided or confirmed signed after queueing but before batching was sent as unsigned. | The new-batch UPDATE joins `sales` and repeats the conditions (completed, no `fiscal_signing_resolved`/`fiscal_signing_reconciled`); queued unbatched rows that no longer qualify are un-queued first. Ids stay bound at creation. Test `TestClaimUnsignedBatch_NewBatchSkipsSalesThatStoppedQualifyingBeforeBatching`; revert-check (qualify filter and un-queue removed) fails it. |
| 2 | MED | A sale reconciled after batching was resent on every retry. | At read-back, reconciled members leave the payload; if the set changed the rest get a NEW batch id (new idempotency key), an unchanged set keeps its key. A voided member stays (it was unsigned when sold). Test `..._ReconciledMemberLeavesTheRetryAndTheKeyChanges`. Receiver contract: a timeout may mean the batch was delivered, so a receiver must treat the same key as idempotent (also in the help topic). |
| 3 | LOW | Token expiry untested. | `TestUnsignedSend_AnExpiredConfirmTokenIsRefused`; the mutation that skips the expiry check now fails it. |
| 4 | LOW | Token check-and-burn not atomic. | Check and burn run under one mutex (this process is the only writer of the key); issue takes the same lock. |
| 5 | LOW | Export GET stamped `exported_at` before writing and had no same-origin check. | The download is refused cross-site (403, no stamp, no audit); `exported_at` is stamped only after the stream completed without error (`MarkUnsignedSalesExportedUpTo`). Test `TestUnsignedSalesExport_CrossSiteIsRefusedAndStampsNothing`. Help topic reworded. |
| 6 | INFO | `claimOnce` does not push `next_attempt_at`. | Invariant documented on `ClaimUnsignedBatch`: safe because `Sender.mu` serialises runs. |
| - | - | Local-day filter untested. | `TestListUnsignedSales_FiltersByTheShopsLocalDay` (22:30Z sale, local day 2026-06-16). |
