# Review: "Create payee and use" confirm is neutral, not red (ut-docs#7314)

- **Card**: universaltill/ut-docs#7314 (complexity:easy, UI).
- **Change**: `web/ui/partials/reports_tips_suggest.html` (the one `UT.confirm`
  call passes `tone: 'neutral'`), `CHANGELOG.md` (Fixed entry), new test
  `internal/pages/tips_payee_create_tone_7314_test.go`.
- **Author**: Opus 5.5 (orchestrator, one-file fix). **Reviewer**: Sonnet 5.5
  subagent (a different model from the author), one round.
- Pre-flight: help topic `web/help/en/reports.md` (~line 640) -> n/a (it
  describes the confirm in prose, never the button colour); `make docs-shots`
  -> n/a (no screenshot shows the dialog); en.json -> no key added or changed;
  `reference/` -> n/a; README -> n/a; RTL/i18n -> no CSS or string change;
  CLAUDE.md UT.confirm rules -> still pass a non-empty `ok` and `opener`.

## What shipped

`till-confirm.js` defaults `opts.tone` to `'danger'` (red `btn danger` OK).
Creating a payout-only payee is not destructive, so the call now passes
`tone: 'neutral'`, the same option the sibling "Correct name" confirm in
`reports_tab_tips.html:117` already uses.

## Findings (Sonnet 5.5, 2026-11-30) - verdict: ship

| # | Sev | Finding | Disposition |
|---|---|---|---|
| 1 | Info | Other tips-surface confirms: the only other one is "Remove payee" (`reports_tab_tips.html:122`), which is destructive, so red is correct. No other non-destructive `UT.confirm`/`hx-confirm` on the tips surfaces. Card is fully covered. | None needed. |
| 2 | Info | Test is real: with the partial reverted it fails with the message naming the missing `tone: 'neutral'`; restored, it passes. It also pins exactly one `UT.confirm` call, so a second call added later forces a conscious update. | None needed. |
| 3 | Low | The test is a text match on one line, not a rendered check of the button class. If the call were reformatted over several lines the regexp would miss it, but the `len(calls) != 1` check would then fail loudly rather than false-pass. | Accepted. |
| 4 | Nit | CHANGELOG wording is plain and user-facing ("normal button colour"), matches neighbouring entries. | None needed. |

No repo-rule violations found (no new string, no native confirm, no modal).

## Tester (Sonnet 5.5 subagent, 2026-11-30)

- New test fails with the template change reverted, passes with it.
- `go test -count=1 ./internal/pages/` ok; `gofmt -l` clean; `guard-i18n`,
  `guard-no-native-confirm`, `guard-no-showmodal`, `guard-rtl-logical-css`,
  `guard-fixed-dates` exit 0.
- Driven check: the real `app.css` + `till-confirm.js` with the `#ut-confirm`
  shell from `base.html`, driven in Chromium. `tone: 'neutral'` gives the OK
  button `btn primary` (blue, focused), no `danger`; without `tone` it is
  `btn danger`. The full Reports > Tips page was not seeded (tips plugin data);
  the Go test pins that the template passes the tone.
- Docs-shots: the edit is inside the partial's inline `<script>` (an option of the UT.confirm call), so no screenshot pixel changes; the surface record was refreshed with `update-docs-shots-surface-hash.sh` (commit trailer `Docs-Shots-Unchanged: true`) after CI's `build` job flagged it.
