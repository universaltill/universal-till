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
  loopback/link-local/private/CGNAT addresses at connect time unless a dev
  build), and a `TestSink`. Settings (per till): `fiscal.unsigned_send.mode`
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
