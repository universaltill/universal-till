# Payment outcome lookup: payment.<key>.status (ut-docs#6577)

**Change.** Where a payment plugin declares `payment.<key>.status`, the till asks it
1. once after an authorize that ended `outcome_unknown` or was stopped at its deadline;
2. before the machine when a locked sale is paid again (`pending` keeps it locked with no second request);
3. at start-up for legs left `asked`/`unknown`;
4. when a manager taps **Ask the provider** (`POST /api/pay/legs/check`, refund permission + fresh PIN, audited).

While authorize runs, `GET /api/pay/card/progress` (signed-in operator, every 3 s, display only) shows `progress`: not on the machine, on the machine, cancelling.

Only `approved` for exactly the asked amount, `declined` or `cancelled` closes anything. Contract: ut-docs
`payment-provider-contract.md`, core seams section A; ADR-0201 §3 and ADR-0136 amendments (Proposed).

**Also fixed.** An app-connected shop whose access token is missing got a till-made decline. On a sale locked
on an unknown payment that decline counted as the provider's answer and unlocked the sale. It now stays unknown.

**No answer never traps the shop.** A failed call, `not_available`, no output, or a plugin switched off keeps the sale locked; New sale frees the till and the
payment is listed for a manager at once (`unknown -> warned`, reason `sale_abandoned`), where Mark as handled needs no plugin.
Found while testing this, older than this change: with the plugin switched off, a second Pay recorded the locked sale as **paid** without asking anyone. It stays locked now.

**Risks to look at**
- *Money goes back* only when a manager chose **Ask the provider** and the answer is "approved" (changed after review, see the end). Guards: the journal row must
  be unchanged since it was read, no reversal may ever have started, the event id is the leg's fixed `reversal:<id>`.
- New journal move `warned -> captured|declined`, only with reason `status_checked`.
- A plugin that answers `declined` when it only failed to reach the provider would free a paid sale. The contract forbids it. Core detects it only by the decline code (see the end). Check this in each plugin review.
- `not_found` right after a call is treated as "maybe too early"; on a later retry it allows the same request id to the machine.
- The progress look is a second call into the plugin during authorize, in the sale-path class like Cancel. On a phone or tablet (2 slots per plugin) a Cancel pressed during a look waits for it, at most 4 s.
- Personal data: none added. The answer is logged through the authorize redaction.

**Tests.** With the lookup switched off: `the machine was asked 2 times, want once`; `reversal = [], want 150 (120 + 30 tip)`. Files: `payment_status_test.go`, `payment_seams_test.go`. Tested against fakes only, no provider.

**Added after the first version**
- New sale (also park, clear, and a basket dropped while the card call ran) sends `payment.<key>.cancel` for a payment of unknown outcome, in the background.
- Pay again repeats a lost cancel: only if the cashier had cancelled this payment and `.status` still says `pending`; then `.status` is asked once more.
- A final `.status` answer spends the request id and frees the sale.
- The refund fail-safe change (PR 3128) is merged in; this branch must follow it.
- Risk: the cancel after New sale is one try. If it is lost, or the plugin cannot stop the machine then (SumUp 1.14.5 in the sandbox, 2026-12-26, ut-docs#8848), the customer can still pay the old request. The New sale message and the help page tell the cashier to look at the machine. The payment is on the manager's list, where **Ask the provider** finds it.
- Red first: `cancel calls = [], want one`; `after a Cancel: 0 new cancel calls, locked true`; `request ids [one], want a second try with its own id`.

**Merged with main after v0.46.0 (2026-12-26).** Main had changed the same code: a locked sale is retried only with its own requests, stays locked
while another payment of it is unknown, and only proof frees it (`paymentVerdict(err)`, `not_charged`). Both rules now hold together:
- a final `.status` answer (`paymentEndedError`) counts as proof in `paymentVerdict(err)`; every other answer goes through main's rule;
- the refund part of this branch (PR 3128) and the `/params/<name>` refund reference are in main already and dropped out of the diff;
- the type `paymentVerdict` is now `statusVerdict` (main has a function of that name).

**No longer dark.** Since this record was written, plugins that declare `.status` were released: on the main branches of Teya (0.4.7), SumUp (1.14.4),
Stripe (1.16.4), Dojo (0.2.1) and ZVT (0.2.2). For a shop with one of them the lookup and the cancel after New
sale start with this till version. The answers of Teya, Stripe, SumUp and ZVT were read against the contract (paid only with the asked amount, `pending` when a call
fails). No run of this till against a provider's sandbox was made.

**Found while joining it with main and with the released plugins:**
- *A SumUp sale would stay locked for ever.* SumUp declares `.status` but refused it while its hidden preview setting is off, the default. Fixed in the plugin
  (v1.14.5 answers in every shop), **which must be out before this till version**. A first fix in core ("a refused question counts as no hook") was dropped, see the end.
- The waiting panel's attribute `data-on-machine` was escaped as JavaScript by `html/template` (guard-no-inline-handlers): renamed `data-progress-*`.
- `GET /pay/card/progress` is `GET /api/pay/card/progress` now: it is data, not a page (guard-help-topics).

**For the reviewer: what the released plugins answer** (source read on their main branches; core was not run against a real provider)

| Plugin | paid | not paid | cannot tell / no answer | second charge |
|---|---|---|---|---|
| Teya | approved, only for the asked amount | declined / cancelled from Teya's final status; `payment_failed` and `reader_timeout` count as pending in core | pending | not_found only when its search shows none; core repeats the same id |
| Stripe | approved, checks request id and currency; two paid ones are pending | cancelled only for a cancelled PaymentIntent | pending | its search can lag: not_found then repeats the same id and idempotency key |
| SumUp | approved, amount and tip checked | declined / cancelled; pending while an earlier try has no proof | pending (from v1.14.5; before, no answer with the preview off) | never says not_found, so core never repeats |
| Dojo | approved, only for the asked amount and currency (`settle()`) | declined / cancelled only when proved; `reader_timeout` counts as pending in core until it sends `not_charged` | pending; no record is pending | not_found only when no session was asked for |
| ZVT | approved for the recorded amount | declined / cancelled | pending | not_found only with a complete record |

**Changed after the independent review (2026-12-26).** The reviewer found, and I confirmed in the code:
- *The exception for a refusing plugin never worked and was not safe.* The runtime builds a `HandlerExitError` only for `.authorize` and `.refund`, so it never fired in a
  real till; my test used a fake that did. Repeating the request could also start a second SumUp checkout. Removed, with its contract text. Every failed call is `pending`
  again, also when the till itself has no provider key.
- *A weak decline freed a locked sale.* `declined` or `cancelled` with a code that proves nothing when `.authorize` says it (`payment_failed`, `reader_timeout`, an unknown word;
  ADR-0261) is `pending` now, unless the answer has `not_charged: true`. Teya and Dojo send `reader_timeout` without it also for payments they confirmed as ended: such a sale
  stays locked, as on v0.46.0, until those plugins say so (ut-docs#8837).
- *A restart sent money back with nobody asked.* The customer may have left with the goods, or paid on another till. An approved payment is listed for a manager after a
  restart, as in v0.46.0. The start-up question only closes what the provider says was not paid.
- *One more automatic path, found while checking the rest.* A sale cleared while the till asks about an unclear payment, and the answer is "approved": it was sent back. It is
  listed for a manager now. What still goes back by itself is what v0.46.0 sends back too: a payment that `.authorize` approved, or that a repeated Pay settled, when the sale then
  fails or is dropped, or the till stops before the sale is saved.
- **Ask the provider** says what to do when the customer already has the goods: Mark as handled.
- *No test guarded the check that stops a second refund* (a payment whose reversal was started is never asked about or settled by an answer). Added:
  `internal/data/payment_leg_status_repo_test.go`; it fails when the check always passes.

**Tests for these changes.** The payment tests of `internal/pages` pass (201). On the reviewed commit 98a6227f0 the changed ones fail: `TestPaymentStatus_ParseVerdict`,
`TestLegReconcile_StatusSettlesWhatTheLastRunLeftOpen`, `TestLegCheck_ApprovedSendsTheReaderTipBackToo`, `TestTender_LockedRetryWithAFailingStatusStaysLocked`,
`TestUnknownPayment_ApprovedAfterTheSaleWasClearedIsListed`. The full test run is left to CI.

Independent review: pending.
