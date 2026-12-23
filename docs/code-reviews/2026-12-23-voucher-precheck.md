# 2026-12-23 gift voucher checked before the card is charged (ut-docs#8655)

Branch `fix/voucher-check-before-card-charge`. Sibling of the stock fix
(`fix/stock-check-before-card-charge`, `pos.CheckStockAvailable`), same
pattern.

## What shipped

In a gift voucher + card split, the voucher's balance and status were checked
only at the reservation on the main till and inside `pos.CompleteSale`, both
after `completeTender` had asked the card plugin to authorize. A refused
voucher charged the card and then sent the charge back.

- `internal/data/voucher_repo.go`: `CheckVoucherRedeemable(v, amountMinor)`,
  the non-forced refusal rule of `DebitVoucherForRedemption` on its own, no
  write: not multi-purpose, not active, balance below the leg, same order,
  same sentinel errors (so the cashier reads the same messages).
- `internal/pages/voucher_sync_proxy.go`: `voucherTenderPrecheck`. For each
  tracked voucher leg it reads the row the tender will be answered by: the
  main till's (existing read-only lookup) when this till is an additional
  till and the main till answers, otherwise this till's own row. Run only
  when the tender also has a leg that is neither a tracked voucher nor cash.
- `internal/pages/pos_api.go` `completeTender`: calls it after the coverage,
  change and non-cash over-tender checks and before the tap gate, reader
  marks, fiscal sign start and authorize. Skipped while the basket is locked
  on a possibly-charged tender (that retry must reach the provider).
- The reservation, `CompleteSale`'s own debit and the captured-leg reversal
  are unchanged: they remain the safety net for a voucher spent while the
  customer is at the card machine.
- `web/help/en/vouchers.md`: one bullet under "Taking a voucher as payment".
  `web/help/img/manifest.json`: topic hash and one surface entry refreshed,
  no screen changed.

The till has no voucher expiry date. The states that stop a voucher being
spent are used up (`redeemed`), cancelled (`void`), balance below the leg,
unknown, and single-purpose; all are covered.

## Tests (red first)

`internal/pages/tender_voucher_precheck_test.go`. Before the fix the four
refusal cases (spent, void, insufficient balance, unknown) and the
additional-till case failed with "the card plugin was asked to authorize 1
time(s)"; after it they pass.

- Voucher + card, voucher refused: no authorize, no refund, the voucher
  message, no sale, basket kept.
- Valid voucher + card completes: one authorize, no refund, voucher debited.
- Safety net: voucher drained during authorize, sale refused at commit, the
  one captured leg reversed once.
- Locked retry skips the early check, asks the provider again, reverses.
- Additional till: a voucher the main till knows is short is refused before
  the card with no POST to the main till; a voucher known only on the main
  till still completes.
- Voucher + cash: no early lookup, the reservation still refuses.
- `internal/data`: table test for `CheckVoucherRedeemable`.
- Adapted: `TestPOSTender_CrossTillVoucherRefusalRefusedBeforeSignAsk_Card`
  (`fiscal_sign_commit_order_7019_test.go`) now drains the voucher on the
  main till during authorize, so it still proves a refused reservation is
  decided before the fiscal ask and the card leg is reversed.

## Review

One independent reviewer (Opus; the code was written on a different model),
on the staged diff. Verdict: approve with fixes. No blocker, no major.

| # | Severity | Finding | Outcome |
|---|---|---|---|
| 1 | minor | The check ran for voucher-only and voucher + cash tenders, where nobody is charged; on an additional till with the main till down that added a second 2 s timeout per voucher leg. | Fixed: run only when a non-voucher, non-cash leg exists. Test added. |
| 2 | minor | Additional till, the lookup times out, this till has no row, but the reservation a moment later would have succeeded: now refused as "not found" where it used to complete. Flapping network only. | Accepted. With the main till really down this is the case the card must not be charged for; the cashier taps again. |
| 3 | minor | Two voucher-only tests passed through the early check instead of the reservation path they were written for. | Fixed by 1: voucher-only tenders skip the early check, both tests exercise the reservation again; my earlier edits to `voucher_sync_proxy_test.go` were dropped. |
| 4 | nit | Help says the card payment "is sent back automatically"; a failed reversal goes to Problems. | Accepted: same wording as the stock topic, and the failed case is covered where Problems is described. |

The reviewer also walked every lookup outcome (not a replica, main till
answers, 404 for a voucher issued here, unreachable), forced debits, same-sale
issue, duplicate legs, whitespace, an older main till that sends no purpose,
kiosk and journal replay, and found no other tender that completed before and
is refused now. It confirmed nothing is written or reserved by the check, and
that the stock branch merges with this one without conflict (stock runs
first).

## Verification

- gofmt, `go build ./...`, `go vet`, `golangci-lint run ./...` (0 issues).
- `go test ./... -timeout 30m`: see the PR for the result. Two tests outside
  this change fail on this Mac only (`internal/channelactions`
  `TestVendoredSchemaIsCurrent`, `internal/cloudsync`
  `TestChannelOrderVendoredSchemaIsCurrent`): they compare vendored schemas
  with the local ut-docs checkout, which sits on another branch; they skip in
  CI where there is no such checkout.
- Guards: data-access, i18n, help-topics, help-drift, help-breadcrumbs,
  help-terms, compliance-claims, competitor-naming, fixed-dates, netaccess,
  core-neutral, mail-addresses, kiosk-engine, wip-commits, private-repo-links,
  deadcode-baseline-growth, docs-shots.
- Not driven in a running till: covered through the real tender handler in
  tests only.

Pre-flight: Till user-visible behaviour: `web/help/en/vouchers.md` updated;
docs-shots n/a (no screen changed, manifest hashes refreshed); `reference/`
n/a (existing lookup reused, no wire or replay change); README n/a. en.json
keys n/a (existing `pos.toast.voucher_*` reused). Translated help topics n/a
(English only, drift guard warns). Plan/price, platform claim, ADR, plugin
type, my./admin UI n/a. Follow-up work: none.

Verdict: approve.
