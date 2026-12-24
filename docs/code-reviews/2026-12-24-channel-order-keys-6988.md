# Review record: channel-order-v1 names two keys the till keeps refusing (ut-docs#6988)

- **Date**: 2026-12-24
- **Scope**: `internal/cloudsync/testdata/channel-order-v1.json` (vendored copy of ut-docs PR 8798),
  `internal/cloudsync/channel_order_directive_test.go` (`undeclaredTopLevelKeys`, `undeclaredDeliveryKeys`)
- **Independent review**: pending

## What changed

ADR-0215 amendment 2026-12-24 adds `never_auto_accept` (read by the cloud, never served to a till) and
`delivery.amount_due_minor` (what a cash order still has to collect; the cloud omits it until a till implements
it) to the contract. The strict decoder keeps refusing both; the drift tests name them as undeclared.
No production code changed.

## Red first

`schema field "never_auto_accept" is refused by the decoder`;
`schema delivery field "amount_due_minor" is refused by the decoder`.

## Tests

`go test ./internal/cloudsync/` with `CHANNEL_ORDER_SCHEMA` set to the ut-docs branch: ok.

## For the reviewer

Merge after ut-docs PR 8798: CI's e2e job compares this copy with ut-docs main and fails until then.
Showing the amount to collect on the till is a later change (the cash-to-courier rule is the owner's).
