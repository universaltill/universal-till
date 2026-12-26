# Refunds fail safe: only a definite reason is a refusal

**Bug.** `refundDeclineKey` knew three codes for "money may have moved". Every other end of a refund call
(`network_error`, `provider_unavailable`, a crash, an empty or unreadable answer) was journaled `declined`. The sale was
free again and a new refund id could pay the customer twice. Reproduced in reviews of two card plugins.

**Change**
- `definiteRefundRefusals` (`refund_refusal.go`): a refund handed to a plugin is `declined` only for a code on this list. All else is `unknown`: same id on
  a repeat, no other refund of the sale (ADR-0136 D9.8). A plugin that is not loaded was never asked: still a plain refusal.
- After an unknown answer, a refusal of the repeat closes nothing. Only an approval or a manager does.
- The same holds when the till itself refuses the repeat (an app shop without a token, a plugin that is not loaded).
- With the plugin switched off, a repeat reached nobody and was recorded as refunded (or, on a sale, as paid). It is refused now.
- Way out without a restart: an `unknown` refund is on **Payments needing attention**; Mark as handled (PIN) closes it. It takes the sale's refund lock, so
  it is refused while a repeat is at the provider.
- Sale side: a trap or Go panic in `.authorize`/`.refund` is `ErrHandlerCrashed` = unknown. While a sale is locked on an unknown payment, only a verdict
  about the payment (`paymentVerdicts`: card declined, cancelled, timed out, ...) frees it. A code such as `terminal_unreachable`, one core does not know, or no code, does not.

**Released plugins, read at origin/main on 2026-12-24**

| Plugin | Plain refusals that stay plain | Now open until repeated or closed by a manager |
|---|---|---|
| Stripe 1.14.0 | provider codes on the list, key and request reasons | `network_error`; `refund_failed` (sent for a 5xx too, and Stripe calls a 500 indeterminate); provider codes not on the list |
| SumUp 1.13.0 | key, merchant and request reasons | `network_error`; every 4xx, because the plugin sends `refund_failed` or the provider's free text |
| Teya 0.4.2 | `refund_denied`, sign-in, setup and request reasons | `provider_unavailable`; a final `FAILURE`, sent as `refund_failed` |
| ZVT 0.1.1 | `declined`, `terminal_busy`, `terminal_unreachable`, setup and request reasons | `no_reply` |
| Demo 1.1.2 | has no refund hook | nothing |
| Dojo 0.1.0 | `refund_denied` and request reasons | `dojo_auth_failed` |
| tax-tr 0.1.1 (in this repo) | none | every failed refund: it exits 1 without a code |

To give plain refusals back, SumUp, Teya and Stripe should send `refund_denied` for a final refusal; Dojo `auth_failed`; tax-tr a listed code.

**Not covered.** SumUp answers `network_error` on a SALE whose start may have reached the reader. Core cannot tell it from a harmless one (Stripe sends the same word when
nothing was charged), so SumUp must answer `outcome_unknown`. A manager's Retry of a failed reversal still uses a new id (ADR-0136 9.6), behind its warning text.

**Risks to look at**: a wrong code on the list is a double refund; a missing one is a refund a manager must close. Text changes are English only.

**Tests**: `refund_fail_safe_test.go`, `gate_crash_test.go`. Red first: `answer = 402 The payment provider declined this refund — try again or choose another method` for nine
cases; `invalid_secret_key: legs = [], want still unknown after ask 2`; `the repeat freed the sale: 402`; `recorded as paid without asking anyone`. Two older tests used an error without a reason as "declined"; they now use `refund_denied`.

**After the first independent review (at 2f968cf5e)**
- H1: a locked sale is freed only by a verdict (`paymentVerdicts`); a decline without a code no longer frees it.
- H2: already refunded or disputed has its own text, without "choose another method".
- H3, first part: the list says not to refund again if the provider shows the refund. Next PR: the manager chooses Refunded or Not refunded.
- M3, not covered: an open refund is known only to the till that sent it. Another till can refund the same sale. Own card in ut-docs.
- M4: the texts name the way out, and a form left open after a manager closed the refund no longer says that the money went back.
- A refusal no longer suggests another method when an earlier refund of the sale was never confirmed, also if a manager closed it: the provider must be checked before cash is paid.
- App connection (dark today): without a token, or with a refused one, a locked sale stays locked, and a refused token is dropped so that the next Pay fetches a new one.
- Second review: `payment_failed` and `reader_timeout` no longer free a locked sale. A released plugin also sends them when the provider reports a lost connection, a timeout or no reason, and we have no provider source that this proves "not charged". A plugin that has the proof adds `not_charged: true` to its decline; only a JSON true counts, and not beside `outcome_unknown` or in an answer of a stopped or crashed handler.
- Found while fixing that: a locked card tap stayed locked although core itself had asked the provider and it said not paid. Core's own proof now frees it (`errTapNotPaid`).
- Manual screenshots: the record is updated without new pictures. No picture shows the refund screen or the payments list (`e2e/tests-docs/docs-shots.spec.ts`).
- New tests for the mutations that survived: crash marking through the real runtime, a leg still `asked`, a handler stopped after it printed a refusal, codes that free a sale.

Independent review: pending.
