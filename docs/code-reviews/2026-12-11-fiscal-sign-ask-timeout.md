# Review: fiscal.sign.ask tender budget 3s to 10s + unsigned-receipt notice wording (2026-12-11)

## What shipped (final)

Owner decisions (2026-12-11): raise the signing wait to 10s; shorten the unsigned-receipt notice.

1. `internal/pages/fiscal_sign_hook.go`: `fiscalSignAskBudget` 3000ms to 10000ms
   (ADR-0041 Decision D amendment, ut-docs PR "ADR-0041 D / ADR-0241 notice wording").
   Test `TestFiscalSignAsk_SlowSignerWithinBudgetIsApproved` (a signer answering at
   3.5s is approved). Verified: with the old 3000ms the test fails ("got 1 unsigned
   markers"), with 10000ms it passes. Existing `TestFiscalSignAsk_TimeoutDeclares` still passes.
2. `receipt.fiscal.not_signed_notice`: "TSE not accessible. This receipt was not signed."
   (ADR-0241 5.3 amendment); `en.meta.json` German reference wording updated; tests and
   help topic follow; docs-shots topic hashes refreshed.

The first draft of this change (a 25s floor in `internal/plugins/wasm_runtime.go`) was
dropped after the review below: the 3s caller-side budget made it a no-op. The
debug-till log failures at ~3s (not 10s) fit this: first sign call after idle
exceeds 3s on the sandbox.

Gates: `internal/plugins` full run green (before the floor was dropped; that package is
now unchanged); pages Fiscal/Receipt/Print tests green; golangci-lint 0 issues;
guards i18n, help-topics, docs-shots, i18n-meta, compliance green.

Pre-flight: ADR-0041 D and ADR-0241 5.3 amendments in the linked ut-docs PR; en.meta.json
updated; breaker interaction: a dead signer now costs up to 10s on each of 3 sales
before the breaker opens (accepted, owner chose 10s).

## Review pass on the first draft (findings kept for the record)

## Findings

### B1 (blocker): the 25 s floor never applies on the live tender path

Every live `fiscal.sign.ask` goes through `dispatchFiscalSignAsk` ->
`askFiscalSign` (`internal/pages/fiscal_sign_hook.go`; callers
`pos_api.go:1043`, `refund_page.go:1420`). `askFiscalSign` wraps the ask in
`context.WithTimeout(ctx, fiscalSignAskBudget)` with
`fiscalSignAskBudget = 3000ms` (`fiscal_sign_hook.go:48`). `EventBus.Ask`
passes that ctx straight to the handler, and `WasmRuntime.handleEvent`
derives its own deadline from it (`cctx, cancel = context.WithTimeout(ctx,
timeout)`), so the effective deadline is min(3 s, timeoutFor) = 3 s, both
before and after this change. The code comment on `fiscalSignAskBudget`
says exactly this: "a net:-holding plugin's wider inner deadline can never
stretch this phase past 3s". Host HTTP calls use the event ctx
(`NewRequestWithContext`), so nothing in the guest outlives 3 s either.

Consequence: change 1 does not fix the reported failure; a sign answer
taking 3-25 s still ends as `fiscalSignFailedBackend` and a permanent
unsigned gap.

The 3000 ms figure is ADR-0041 Decision D (tender-phase budget table,
`fiscal.sign.ask` 3000 ms), an accepted, binding ADR. Raising it needs an
ADR-0041 amendment (dated note, owner decision) first, then a change to
`fiscalSignAskBudget` (and the floor in `timeoutFor` so the inner deadline
is not the shorter one).

### B2 (blocker for diagnosis): the "10 s" evidence does not match this path

With a 3 s caller budget, a `fiscal.sign.ask` cannot fail at 10 s. The
10 s figure is `netTimeout`, which applies to events without an outer
shorter budget: e.g. `fiscal.sign.start` (async, 15 s ctx, 10 s wasm
deadline) or another net-plugin event. `fiscal.provider.status.ask`
(5 s budget) and the breaker probe also do not fit. Before choosing the
fix, the debug-till log line should be re-read to name the event type and
the elapsed time. If the sign ask actually failed at 3 s, the real
question is whether ADR-0041's 3 s is enough for a cold fiskaltrust
sandbox call (B1's amendment); if a different event failed at 10 s, the
fix belongs there.

### F1 (major): the new test passes while the bug is present

`TestWasmRuntimeFiscalSignAskTimeoutFloor` asserts only `timeoutFor`'s
return value. It stays green with B1 unfixed. A test that proves the fix
drives `dispatchFiscalSignAsk` with a signer that answers after more than
3 s (test seam: a Go handler sleeping, or the existing
`fiscalsign_*_guest` with a delay) and asserts `fiscalSignApproved`; it
fails today.

### F2 (major): notice wording change contradicts accepted ADR-0241 Decision 5.3

ADR-0241 (Accepted 2026-12-04, legal-reviewed) fixes the English source of
this exact notice in Decision 5.3 ("Security device (TSE) not reachable or
failed. This receipt was not signed.", German reference "TSE nicht
erreichbar oder ausgefallen. Dieser Beleg wurde nicht signiert.") and says
"A change to ... the Decision 5 wording ... is an amendment to this ADR,
not a card." The owner's request is the decision, but it must be recorded
as a dated amendment note on ADR-0241 5.3 (ADR-0007: supersede/amend
first), and `web/i18n-meta/en.meta.json` for the key (`review: legal`)
still carries the old German reference wording and should be updated in
the same change. Existing translations of the key in other locales still
say "not reachable or failed"; Weblate will flag them as needing review
once the source changes (expected, not a blocker).

Wording honesty: "TSE not accessible. This receipt was not signed." states
a fact, makes no compliance claim, and keeps ADR-0056's permanent-gap
meaning (no promise of later signing). Guard-compliance-claims passed.
Minor: the help text now says the notice also prints when the owner
switched signing off; that is accurate (switch/breaker skips are declared
as the outage gap kind, so `print_api.go` prints this notice), but "not
accessible" is a slightly loose description of an owner switch-off.
Accepted.

### Questions from the brief

- Other deadlines wrapping the ask: the only shorter one is the 3 s
  `fiscalSignAskBudget` (B1). The HTTP server sets no `WriteTimeout` /
  `ReadTimeout` (`internal/httpserver/timeouts.go`, deliberate), there is
  no htmx/client request timeout in `web/`, and `dispatchFiscalSignAsk`
  detaches from client cancellation (`context.WithoutCancel`,
  ut-docs#6910). So a raised budget would not be cut short by the server,
  but nothing caps a cashier's wait except the budget itself.
- Breaker interaction: today 3 failures cost 3 x 3 s = 9 s spread over
  three sales. If the budget were raised to 25 s via the ADR amendment, it
  would be 25 s per sale for up to three sales (not 75 s on one sale)
  before the breaker opens; the 30 s probe uses the 5 s status budget and
  is unaffected. 25 s on a till checkout is long against ADR-0003 /
  ADR-0041's tender budget intent; an amendment should weigh a smaller
  value (for example 8-10 s) or a warm-up ping before the first sale after
  idle instead.
- Over-widening: the floor matches `eventType == "fiscal.sign.ask"`
  exactly, only for net-permitted plugins, and only for core events
  (hop 0, not scheduled, via `timeoutForEvent`). `fiscal.sign.start`,
  `fiscal.order.*` and `fiscal.provider.status.ask` are not widened.
  Correct, but moot because of B1.

### Other checks

- No schema, money, data-access or permission change. No personal names or
  real shop names in the diff.

## Verdict

**CHANGES REQUESTED.** Do not merge change 1 as is: it is a no-op on the
path it claims to fix and its test is a false pass. Change 2 (wording) is
fine in content but needs the ADR-0241 5.3 amendment note and the
`en.meta.json` German reference update before it lands.

Pre-flight: en.json key changed -> `en.meta.json` NOT updated (F2);
help topic updated + docs-shots refreshed; reference/ADR -> ADR-0241 5.3
amendment missing (F2), ADR-0041 Decision D amendment needed for any
budget change (B1); README n/a; mirrors n/a; review record: this file.

## Deferred / follow-up

- Re-read the debug-till log to name the event that failed at 10 s (B2).
- ADR-0041 Decision D amendment (owner) if the tender sign budget is to
  grow; then raise `fiscalSignAskBudget` with a dispatch-level test (F1).
- Consider a signer warm-up (status ping on idle) as an alternative to a
  long tender budget.
