# Review: refund screen and journal name payment methods as the tender screen does (2026-12-21)

## Change
The refund screen's method list printed each method id as its option text
(`web/ui/pages/refund.html`: `>{{ . }}</option>`), and the journal detail's
tender chip and Payments section (`web/ui/pages/journal_detail.html`) and the
journal list's tender column (`web/ui/partials/journal.html`) went through
`tenderLabel`, which only knows the built-in ids and prints any plugin
method's id as-is. A German test shop with payment-zvt saw "cash"/"zvt" in the
refund list and "Zahlungen: zvt" on the refund's journal page. The tender
screen names a method by its `payment_methods.name` through T (built-ins hold
`tender.*` keys, a plugin method holds its manifest entry label, e.g.
"Card (ZVT terminal)").

Fix, one naming path:
- `POSRepo.PaymentMethodNames`: id -> name for every row, active or not (a
  method whose plugin was turned off keeps its name in history).
- `pages.paymentMethodLabels` (was `legMethodLabels`, active rows only): those
  names through T; built-in ids (their locale key wins over a stored literal,
  as on the receipt) and a name equal to the id (EnsurePaymentMethod
  placeholder) are left out so the caller falls back.
- `httpx.MethodLabel(locale, labels, id)` (template `methodLabel labels id`):
  the label from the map, else `tenderLabel`'s text. Used by the refund
  screen, journal detail, journal list (page and post-tender mini journal),
  the refund approval summary, the open-refund notice and Payments needing
  attention, which before fell back three different ways (raw id,
  `receiptMethodLabel` title-casing, `tenderLabel`). No vendor or plugin id
  list in core: names come from the data the plugin already registers.
- The receipt's `receiptMethodNames` reads the same repo method, so a reprint
  after the plugin is turned off names it like the journal.

No new i18n keys. Help: `web/help/en/sell.md` step 6 says the methods are named
as on the Pay buttons (no screenshot change).

## TDD
`internal/pages/refund_method_names_test.go`
`TestRefundFlow_MethodsShowTheirNamesNotRawIDs`: sale paid with a plugin
method labelled "Card (Demo terminal)"; the refund list shows "Cash" and the
label, not the ids; after the refund and turning the method off, the journal
detail of the sale and of the return show the label in the chip and the
Payments row. Red before the fix (all 12 assertions), green after.

## Not changed
The reports Payments tab (`reports_tab_payments.html`) still uses
`tenderLabel`; it has its own aggregation path and was not part of this bug.
