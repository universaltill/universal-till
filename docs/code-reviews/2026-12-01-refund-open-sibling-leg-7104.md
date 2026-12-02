# Review: refuse a new refund while another refund leg of the sale is open (ut-docs#7104)

- **Change**: branch `fix/7104-refund-open-sibling-leg` (universal-till#2768),
  `main` merged in after #7045 (in-flight guard) and #7134 (bound approval).
  `POST /api/refund` refuses a refund while another refund leg of the same
  sale is `asked`, `captured`, `unknown` or `warned` (409
  `refund.error.other_refund_open`; 503 `refund.error.journal_unavailable` if
  the journal read fails). `GET /refund/{receipt}` reuses the open leg's
  attempt id, so repeating the same refund keeps the same journal key and is
  re-asked. Docs: ut-docs#7132 (ADR-0136 D9.8 amendment).
- **Pipeline**: BA, Architect, Dev and Tester ran on Sonnet in routine `:41`.
  This review is one combined independent Tester + Reviewer on Opus 5.5
  (different model from Dev), run on the merged diff `origin/main...HEAD`.
- **Pre-flight**: user-visible: one new error message (en.json + en.meta.json
  only, ADR-0160). `web/help/`: updated (`payments.md`, `sell.md`,
  `reports.md`; manifest hashes regenerated, prose only). No screen layout
  change, so no screenshots were looked at. ADR: ut-docs#7132. README: n/a.
  Migration: none. Data access: new SQL is in `internal/data` only.

## What shipped

| Item | Change |
|---|---|
| `internal/data/payment_leg_journal_repo.go` | `OpenRefundLegs(sale)`: refund keys in `[refund:<S>:, refund:<S>;)` whose newest row is asked/captured/unknown/warned, oldest first, capped by `legJournalScanMax`. `RefundLegAttemptID(key, sale, method)`: parses `<attempt>:<16 lower-hex>`, false otherwise. |
| `internal/pages/refund_page.go` POST | New order: same-key checks, #7045 in-flight guard, sale lock, input/leg validation, journal `Latest` (same key), **#7104 open-leg refusal**, bound approval (#7134), `EnsurePaymentMethod`, `fiscal.sign.start`, `tapRefundMainOnly`, provider call. |
| `internal/pages/refund_page.go` GET | Attempt id = the oldest open leg's parsed attempt id, else a fresh uuid; a read error falls back to a fresh uuid (the POST then fails closed). |

## Review focus and results

- **Approval still enforced before any provider call**: yes. The approval
  block moved below the journal checks but stays above `EnsurePaymentMethod`,
  the fiscal start and the provider dispatch; every path out of it either
  returns (prompt) or continues as the approved actor. The early non-HTMX
  403 (line 812) is unchanged. No bypass found. Side effect, accepted: a
  session without the refund permission now sees `already_sent`,
  `refunded_not_recorded` or `other_refund_open` without a PIN prompt. These
  are refusals only, nothing state-changing, and no PIN token is consumed.
- **Fiscal start ordering**: improved. On `main` the same-key `Latest` check
  ran after `fiscal.sign.start`; now both journal refusals run before it, so a
  refused refund opens no TSE transaction (asserted: `starts == 0`).
  `tapRefundMainOnly` stays after the fiscal start, as on `main`.
- **Concurrent refunds on different keys**: the check and the later `AskLeg`
  both run under `refundSaleLocks.lock(detail.ID)` held to handler end, so on
  one till they cannot interleave. Cross-till stays ADR-0011's accepted race
  (each till has its own journal), unchanged by this card.
- **Key bound**: `';'` is `':' + 1`, BINARY collation on `request_id`
  (migration 115, no NOCASE), so `S1` never matches `S10`. An attempt id with
  a `:` is rejected by `RefundLegAttemptID` (GET then mints a fresh id; fail
  soft, POST still refuses the different key).
- **Unblocking**: an `unknown`/`asked` leg becomes `warned` at the next boot
  (`leg_reconcile.go`) and is then listed under Payments needing attention;
  Resolve makes it `resolved`, which no longer blocks. A refund with no
  attempt id (old cached form) always gets a fresh key and is refused while a
  leg is open: correct, fail closed.

## Findings

| # | Sev | Where | Finding | Status |
|---|---|---|---|---|
| F1 | low (copy) | `web/locales/en.json` `refund.error.other_refund_open`, `web/i18n-meta/en.meta.json` | The message says "or ask a manager to check it under … Payments needing attention". An `unknown` refund leg is only listed there after a till restart (boot reconcile), so before a restart the manager finds nothing. The existing `journal.refund_status.pending_explain` already says "after the till restarts". Suggested text: "…repeat the same refund to settle it. If that is refused, or the till has restarted since, ask a manager to check it under Settings → Payments → Payments needing attention." and the meta description to match. | **fixed** by the orchestrator in en.json and en.meta.json; guard-i18n and guard-i18n-meta re-run green. The cleaner fix is the existing follow-up (list `unknown` refund legs live). |
| F2 | nit | GET reuse | The reopened screen reuses the attempt id but does not pre-fill the open refund's lines/method/leg, so the operator must re-pick them identically or get the 409. | **deferred**: already a listed follow-up on the card. |
| F3 | nit | `OpenRefundLegs` | Two open legs on different keys (only possible from pre-#7104 data) block every new refund until reboot reconcile; GET picks the oldest. | **accepted**: fail closed, unblocked by boot reconcile + Resolve. |

## Verification

- `go build ./...`, `go vet ./internal/pages ./internal/data`, `gofmt -l internal/`: clean.
- `go test ./internal/data -run Journal`: ok. `go test ./internal/pages -run 'Refund|7104|7045|7134'`: ok (38.9 s).
- Guards exit 0: `guard-i18n`, `guard-i18n-meta`, `guard-help-topics`,
  `guard-help-breadcrumbs`, `guard-help-terms`, `guard-data-access`,
  `guard-compliance-claims`, `guard-fixed-dates`.
- **Mutations** (each reverted, tree verified clean afterwards):
  1. Open-leg refusal disabled (`if false && o.RequestID != legKey`): 4 tests
     fail (`OtherPaymentWhileUnknown`, `ChangedQtyWhileUnknown`,
     `OtherMethodCashWhileUnknown`, `EachOpenStateBlocks`).
  2. GET mints a fresh uuid instead of the open attempt id:
     `TestRefundPage_ReopenReusesOpenAttemptID_7104` fails
     ("reopened attempt id = <uuid>, want att-A").
  3. `:` bound dropped in `OpenRefundLegs` (`refund:<S>` .. `refund:<S>\xff`):
     `TestOpenRefundLegs_ExactSale_7104` fails.
- Tests assert real expected values (409 + the English text of the key,
  provider call counts, journal row counts, zero return sales, zero fiscal
  starts, ask number 2 on the settled re-ask).

## Verdict

Ship (F1 applied). No correctness or security defect found
in the ordering, locking or key handling.
