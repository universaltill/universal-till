# Review: page-zoom spec waits for WebKit's emulated motion (ut-docs#7680)

Date: 2026-12-12 · Branch `fix/7680-webkit-zoom-motion-wait` · Lane `lane:cloud-41`
Built by Sonnet (Dev subagent); tested by a separate Tester subagent; reviewed
by Opus 5.5 in a fresh context (complexity:easy routing).

## What shipped
Test-only, one file: `e2e/tests/page-zoom-2942.spec.ts`.

- New `motionOn(page)`: `emulateMedia({ reducedMotion: 'no-preference' })`,
  then wait until `matchMedia('(prefers-reduced-motion: reduce)')` no longer
  matches. Used by `open()`, the keyboard half of the "no press (a scripted
  navigation)" test, and the cross-document reveal test (which had its own
  inline wait on `!UT.motionOff()`).
- Cause of the 3/3 WebKit failure: WebKit applies emulated media
  asynchronously. Until it does, `UT.motionOff()` is true and
  `web/ui/layouts/base.html` (`htmx:beforeTransition`, ~line 712) cancels the
  boosted View Transition, so the script click (no actionability wait) created
  no transition and `finishMotion` timed out with `finished` still `pending`.
- The wait is on the media query, not `UT.motionOff()`: that is also true at
  effects level light, and the Light test calls `open()` at light (the Dev's
  first version hung there). Same approach as `tree-pane-zoom-2943.spec.ts`
  lines 59-64.
- Card item 2 (`phone-orders-cards-3357`, WebKit "XMLHttpRequest cannot load
  …/ui/main-till-status due to access control checks."): already covered on
  main by the same-origin abort exemption in `watchConsole`
  (`e2e/tests/helpers.ts`, universal-till#2963). Checked the exact message
  against `xhrAbort` and the origin normalisation: exempt within 3 s of a
  navigation. No change.

## Verification
- Chromium: `npx playwright test tests/page-zoom-2942.spec.ts --repeat-each=3`
  twice, 60/60 passed (Tester).
- False-pass check (Tester): with the `emulateMedia` line removed from
  `motionOn`, exactly the 7 tests that call it time out in the wait; the 3 that
  don't still pass. Restored, tree clean.
- Guards: fixed-dates, e2e-fixtures-import, e2e-no-browser,
  e2e-no-lan-discovery, e2e-no-update-check, e2e-till-cleanup,
  reader-not-in-e2e, ci-tests-sandboxed, private-repo-links, i18n: all OK.
- WebKit could not run in this cloud session (Playwright download hosts are
  blocked by its network policy); the PR's `webkit-phone` CI job is the WebKit
  run.

## Findings
| # | Severity | Finding | Outcome |
|---|---|---|---|
| D1 | major (caught in Dev) | Waiting on `!UT.motionOff()` hangs the Light test (motionOff is true at light). | Fixed: wait on the media query. |
| R1 | nit → major (CI) | The wait read a fresh `matchMedia`, the product reads the list cached at load (`ut-motion.js:47`). The first `webkit-phone` run (job 150697711467) proved they can disagree: the cross-document test failed once with `dir` null (pagereveal still saw `motionOff()` true), passing on retry. | Fixed with the reviewer's own condition: `!matchMedia(q).matches && (UT.fxLevel === 'light' \|\| !UT.motionOff())`. Chromium 20/20 after. |
| R2 | nit | `popup-zoom-2944.spec.ts:111,435` and `tree-pane-zoom-2943.spec.ts:282` call `emulateMedia` after `goto` with no wait; same race in principle, but each next step is a Playwright locator action that covers the gap. | Accepted; not in the card's acceptance. Revisit (shared helper) only if they flake. |

Reviewer also checked: the 2 s watchdog, a full-page fallback navigation and a
non-trusted click cannot produce a `pending` `finished`; `emulateMedia`
survives `page.goto`; `motionOn` before `instrument` has no ordering issue; the
cross-document test loses nothing at the pinned `full` level.

Pre-flight: help topic n/a (test-only); reference docs n/a; README n/a; i18n n/a; review record updated (this file).

## CI evidence
First `webkit-phone` run on the PR: the target "no press" test passed at the
first attempt (it failed 3/3 before). Two retry-passing entries: the
cross-document test (R1, fixed above) and `tree-pane-zoom-2943.spec.ts:377`
"back-to-back pane swaps" (`__zooms.length === 1` wait timed out). The latter is
untouched by this PR and was already listed on the card as a separate flake;
not in this card's acceptance, follow-up ut-docs#8138.

## Verdict
Approve. Merge once CI, including `webkit-phone`, is green.
