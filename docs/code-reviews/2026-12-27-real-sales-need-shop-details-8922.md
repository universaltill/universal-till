# Real sales need the shop's name and address (ut-docs#8922)

**Independent review: pending.**

## What changed

- `rejectRealSalesOn`, the one check of every writer, also refuses while the seller's name or address is empty in a market whose signer the shop chooses.
- The same check refuses to empty either one while real sales are on: the settings page, the invoice form and the settings that come from the cloud.
- A till that already sells for real is not stopped. Only the change is refused.

## Risks

- A shop that has only a store name must enter both under Settings, Invoices, before it can go live. The refusal says so.
- Whether the text is a true address is not checked.

## Tests

- `internal/pages/real_sales_details_test.go`: seen red, then green. Both present, no name, no address, the invoice form, another writer, another market.
