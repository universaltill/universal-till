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
- *Money goes back automatically* after a restart when the provider says "approved" (the existing rule for a captured leg, ADR-0136 9.5). Guards: the journal row must
  be unchanged since it was read, no reversal may ever have started, the event id is the leg's fixed `reversal:<id>`.
- New journal move `warned -> captured|declined`, only with reason `status_checked`.
- A plugin that answers `declined` when it only failed to reach the provider would free a paid sale. The contract forbids it; core cannot detect it. Check this in each plugin review.
- `not_found` right after a call is treated as "maybe too early"; on a later retry it allows the same request id to the machine.
- The progress look is a second call into the plugin during authorize, in the sale-path class like Cancel. On a phone or tablet (2 slots per plugin) a Cancel pressed during a look waits for it, at most 4 s.
- Personal data: none added. The answer is logged through the authorize redaction.

**Tests.** With the lookup switched off: `the machine was asked 2 times, want once`; `leg = warned/"till_restarted", want reversed/""`;
`reversal = [], want 150 (120 + 30 tip)`. Files: `payment_status_test.go`, `payment_seams_test.go`. Tested against fakes only, no provider.

**Added after the first version**
- New sale (also park, clear, and a basket dropped while the card call ran) sends `payment.<key>.cancel` for a payment of unknown outcome, in the background.
- Pay again repeats a lost cancel: only if the cashier had cancelled this payment and `.status` still says `pending`; then `.status` is asked once more.
- A final `.status` answer spends the request id, and frees the sale whatever decline code comes with it.
- The refund fail-safe change (PR 3128) is merged in; this branch must follow it.
- Risk: the cancel after New sale is one try. If it is lost, the customer can still pay the old request. The payment is on the manager's list, where **Ask the provider** finds it.
- Red first: `cancel calls = [], want one`; `after a Cancel: 0 new cancel calls, locked true`; `request ids [one], want a second try with its own id`.

**Merged with main after v0.46.0 (2026-12-26).** Main had changed the same code: a locked sale is retried only with its own requests, stays locked
while another payment of it is unknown, and only proof frees it (`paymentVerdict(err)`, `not_charged`). Both rules now hold together:
- a final `.status` answer (`paymentEndedError`) counts as proof in `paymentVerdict(err)`; every other answer goes through main's rule;
- the refund part of this branch (PR 3128) and the `/params/<name>` refund reference are in main already and dropped out of the diff;
- the type `paymentVerdict` is now `statusVerdict` (main has a function of that name).

**No longer dark.** Since this record was written, plugins that declare `.status` were released: on the main branches of Teya (0.4.7), SumUp (1.14.4),
Stripe (1.16.4), Dojo (0.2.1) and ZVT (0.2.2). For a shop with one of them the lookup, the automatic return after a restart and the cancel after New
sale start with this till version. The answers of Teya, Stripe, SumUp and ZVT were read against the contract (paid only with the asked amount, `pending` when a call
fails). No run of this till against a provider's sandbox was made.

**Found while joining it with main and with the released plugins:**
- *A SumUp sale could stay locked for ever.* SumUp declares `.status` but refuses it (exit code 1) while its preview setting is off, which is the default and
  hidden from shops. The till took that as "pending", never repeated the request, and a payment the customer had made could not finish the sale. Now a
  plugin that ran and refused the question (`verdictRefused`) is treated as one without the hook: Pay sends the same request id again, as main does today.
  A plugin that cannot be reached, was stopped or crashed still counts as pending. Red first: `sales = 0, authorize ids = [one], want one sale and the
  same id twice`. The contract (ut-docs, section A) says that every failed call is `pending`: it needs this exception.
- The waiting panel's attribute `data-on-machine` was escaped as JavaScript by `html/template` (guard-no-inline-handlers): renamed `data-progress-*`.
- `GET /pay/card/progress` is `GET /api/pay/card/progress` now: it is data, not a page (guard-help-topics).

**For the reviewer: what the released plugins answer** (source read on their main branches; core was not run against a real provider)

| Plugin | paid | not paid | cannot tell / no answer | second charge |
|---|---|---|---|---|
| Teya | approved, only for the asked amount | declined / cancelled, only from Teya's final status of a known try | pending | not_found only when its search shows none; core repeats the same id |
| Stripe | approved, checks request id and currency; two paid ones are pending | cancelled only for a cancelled PaymentIntent | pending | its search can lag: not_found then repeats the same id and idempotency key |
| SumUp | approved, amount and tip checked | declined / cancelled; pending while an earlier try has no proof | exit 1 with the preview off, else pending | the repeat goes to its own attempt record |
| Dojo | approved once Dojo shows it captured; `status.go` returns the asked amount without comparing it itself (`settle()` was not read) | declined / cancelled only when proved | pending; no record is pending | not_found only when no session was asked for |
| ZVT | approved for the recorded amount | declined / cancelled | pending | not_found only with a complete record |

Independent review: pending.
