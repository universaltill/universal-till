# Review: tips payee refusal styled as an error (ut-docs#7315)

- **Change**: `web/ui/partials/reports_tips_suggest.html` (the
  `[data-tips-payee-error]` span gets class `tips-payee-error`),
  `web/public/app.css` (danger colour, bold, ⚠ mark; `display: block` only
  under `:not([hidden])`), new test
  `internal/pages/tips_payee_error_style_7315_test.go`.
- **Author**: Opus 5.5 (orchestrator, one-file fix: `[no-subagent: two-line
  template/CSS change]`). **Tester**: Sonnet 5.5 subagent. **Reviewer**:
  Sonnet 5.5 subagent (a different model from the author), one round.
- **Pre-flight**: help topic → n/a (`web/help/en/reports.md` describes the
  refusal in prose, never its colour); `make docs-shots` → n/a (no screenshot
  shows the refusal state); en.json → no key added or changed; `reference/` →
  n/a; README → n/a; RTL → logical properties only.

## What shipped

A refused "Create payee and use" (409 name held, 400, 500) used to render in
the `td.muted` grey, the same as the informational "reused" note, because
app.css has no global `.error` rule. It now renders in `var(--danger)`
(light #dc2626 ≈ 4.8:1 on white; dark theme overrides to #f87171), bold, with
a ⚠ mark so colour is not the only cue (WCAG 1.4.1). The `hidden` attribute
still hides the span.

## TDD

`TestTipsPayeeError_StyledAsAnError_7315` failed before the fix (span lacks the
class; no danger rule; no mark) and passes after. A first draft false-passed
the span check (`data-tips-payee-error` contains the class name); tightened to
the `class` attribute before the fix went in.

## Findings (Sonnet 5.5, 2026-11-30) — verdict: ship

| # | Sev | Finding | Disposition |
|---|---|---|---|
| 1 | Low | The CSS check is a text match, not a cascade check: a later, more specific rule re-greying the span would still pass. | Accepted: guard-style test, same shape as the other app.css tests in `internal/pages`; the Tester's driven run checked the computed colour. |
| 2 | Nit | The ⚠ generated content is likely announced ("warning sign"). | Accepted: same precedent as `.x-report-print-msg .error::before`. |
| 3 | Nit | `role=alert` on a span that goes from hidden to shown is announced inconsistently by some screen readers. | Pre-existing, not a regression. |
| 4 | Follow-up | Other bare `class="error"` spans may be unstyled too (`card_reader_picker.html:64`, `subscription_panel.html:16`, `settings/move_approval.html:27`, `card_reader_settings_body.html:87`). | Out of scope; filed as a Backlog card. |

## Tester (Sonnet 5.5, 2026-11-30) — pass

- Red/green: with both product files reverted the new test fails on all three
  checks; restored, it passes. `go test ./internal/pages/` ok;
  `guard-rtl-logical-css.sh`, `guard-i18n.sh` pass.
- Driven run (built till, Playwright): the real page, CSS, JS and a real 409
  from `POST /api/reports/tips-payees` ("A till user with this name exists…").
  Only `GET /api/reports/tips-suggestions` was fulfilled by `page.route` with
  the real partial (the plugin bus can't be seeded in e2e). Dark theme by
  injecting `/themes/dark.css`.
- Before the refusal: span `display: none`. After: `display: block`, light
  `rgb(220, 38, 38)`, dark `rgb(248, 113, 113)`, weight 600, "⚠ " mark in the
  same colour; 1280x800 and 390x844 both, no horizontal scroll.
- Not checked: RTL, German, 10-inch/kiosk sizes.

## CI follow-up

`guard-docs-shots` failed on the PR (surface files changed). No docs-shots
spec under `e2e/tests-docs/` covers Tips or payees, the refusal span is hidden
unless a POST is refused, and the new CSS targets only the new
`.tips-payee-error` class (used nowhere else). So no rendered screenshot pixel
changes: refreshed the surface record with
`scripts/ci/update-docs-shots-surface-hash.sh` instead of a full
`make docs-shots`.
