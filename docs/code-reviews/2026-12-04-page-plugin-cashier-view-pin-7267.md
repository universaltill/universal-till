# Review: pin that core does not role-gate a page plugin's view (ut-docs#7267)

Date: 2026-12-04. Independent review (Opus 5.5; code by a Sonnet Dev agent).
Full record: ut-docs `code-reviews/2026-12-04-cashier-receipt-picker-7267.md`.

## What shipped

Test only: `internal/plugins/wasm_views_agent_test.go`
`TestViewQuery_PagePluginCashierReadsSalesView_7267`. A plugin without
`ai.agent`, holding `view:sales` and `sales.receipts.v1` in `views_used`,
reads the view in a cashier's and a manager's ui ask, with no denial
audited. The ai.agent cashier refusal (`..._AIAgentCashierGetsNoSalesView_4143`)
stays. No production code change.

## Findings

- Nit, accepted: the manifest comes from the helper `aiAgentManifest`,
  which builds a plain manifest (no `ai.agent` permission); correct, oddly
  named.
- Security check: `/journal` and `/ui/journal` carry no permission check, so
  a cashier already sees per-receipt rows of any day; the page plugin's
  picker is narrower. No widening.

## Extra verification

`go test ./internal/plugins/ -run 'PagePluginCashier|AgentRead|AIAgentCashier' -count=1`
ok (new test ran, PASS); `gofmt -l internal/plugins` clean;
`scripts/ci/guard-fixed-dates.sh` clean. Tester's mutation check accepted.

## Verdict

Approve.

## Deferred

None.

Pre-flight: review record added; `web/help/` n/a (no behaviour change);
`en.json`/meta n/a; `docs/reference/` n/a (contract lives in ut-docs
`reference/contracts/plugin-views.md`, updated there); README n/a.
