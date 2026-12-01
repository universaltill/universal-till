# Review: wizard country-step race in template-matrix-ui-6332 (ut-docs#7325)

- **Change**: `e2e/tests/template-matrix-ui-6332.spec.ts` (setup wizard
  test, step 2). Test code only; no product change.
- **Author**: Opus 5.5 (orchestrator, one-file fix: `[no-subagent: one
  spec, seven lines]`). **Reviewer**: Sonnet 5.5 subagent (a different
  model from the author), one round.
- **Pre-flight**: help topic → n/a (no product behaviour changed);
  `make docs-shots` → n/a; en.json → no key; `reference/` → n/a; README →
  n/a; RTL → n/a (test only).

## Cause

The test clicked Continue on step 1, then read `gb.isVisible()` straight
away. `isVisible()` does not wait, so it could run before Alpine set
`step === 2`. GB then read as hidden, and the test clicked "Show all
countries". With no detected country, `showAllCountries` starts true and
`x-show="!showAllCountries"` hides that button for good
(`web/ui/pages/setup.html:228,250`). The click waited out the 45 s timeout.
CI saw this as `aria-expanded="true"` on a not-visible button, which is the
failure reported on the card (main `3232293f`, job 141670673937).

## Fix

Wait until either GB or the "Show all" button is visible
(`expect(gb.or(showAll).first()).toBeVisible()`), then decide. That covers
three cases: no country detected (GB shown, button hidden), GB detected
(both shown, so `.first()` avoids a strict-mode violation), and another
country detected (only the button shown). If step 2 never appears, the test
now fails loudly at that `expect`, not at a mis-click.

## Verification

- `npx playwright test --project=templates -g "setup wizard" --repeat-each 20`
  against `run-till-templates.sh 8106`: 60/60 passed. That is 40 runs of the
  fixed test (de + fa) plus the neighbouring wizard test.
- The whole file (`-g "at 360px"`, 6 tests): passed.
- Not reproduced red locally: the flake needs CI's slower runners. The
  cause comes from the CI evidence plus the template, and the reviewer
  confirmed it independently.

## Review findings

- Verdict: **ship**.
- `e2e/tests/login.spec.ts:~883,~951` uses `if (await btn.isVisible())`,
  but only after `step(2).locator('h1').waitFor()`, so it does not have the
  same race. No card.
- Nit, accepted: a `waitFor` on the step heading would also have worked.
  The `or()` form is stricter.
