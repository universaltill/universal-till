# Review: zoom specs wait for the product's motion predicate (ut-docs#8138)

Date: 2026-12-12 · Branch `fix/8138-webkit-zoom-motion-wait` · complexity:easy
Built by Sonnet (Dev); reviewed by Opus 5.5 in a fresh context (different model).

## What shipped
Test-only, e2e:

- `e2e/tests/helpers.ts`: shared `motionOn(page)`, moved verbatim from
  `page-zoom-2942.spec.ts` (the ut-docs#7680 version): `emulateMedia({
  reducedMotion: 'no-preference' })`, then wait until a fresh
  `matchMedia('(prefers-reduced-motion: reduce)')` no longer matches AND
  (`UT.fxLevel === 'light'` or `!UT.motionOff()`).
- `page-zoom-2942.spec.ts`: local copy removed, imports the helper.
- `tree-pane-zoom-2943.spec.ts`: `openItems()` (fresh-matchMedia-only wait)
  and the help-search test (no wait) now call `motionOn`.
- `popup-zoom-2944.spec.ts`: `openSale()` and the bug-report panel test (no
  wait) now call `motionOn`. This also closes R2 of the ut-docs#7680 review.

## Cause, verified against the product code
- `web/public/ut-motion.js:48-51`: `UT.motionOff()` reads a MediaQueryList
  created once at load (`reduce.matches`) OR `UT.fxLevel === 'light'`
  (`fxLevel` read once from the `fx-*` class on `<html>`).
- `web/public/app.js` `htmx:afterSettle` (~line 4197) returns first on
  `motionOff()` (app.js's wrapper, which delegates to `UT.motionOff()`), then
  needs an operator trigger (`click`/`submit`), a PANES target and
  `evt.target === t`, then calls `zoomPane(t)`. `zoomPane` itself has no motion
  gate: it bails only on no `el.animate`/`UT.takeOrigin`, an open `<dialog>`,
  a zero or off-screen pane box; a missing origin falls back to bottom centre.
  None of these depends on emulated media or a pending effects-level change
  (`setLevel` is asserted 204 and the page's `fx-<level>` class is asserted
  before `motionOn`). So the cached `UT.motionOff()` is the only
  motion-dependent gate, and waiting on it is sufficient.
- The popup zoom (`ut-motion.js:313`, `:365`) and the page zoom (base.html)
  gate on the same `UT.motionOff()`, so one helper covers all three specs.
- The old `openItems()` wait read a fresh `matchMedia()`, which in WebKit can
  flip before the load-time list does (proved on the ut-docs#7680 PR's first
  `webkit-phone` run); the click then hit `motionOff() === true`, no
  `animate()` was called and `__zooms.length === 1` timed out. Consistent with
  the reported flake.

## Findings
| # | Severity | Finding | Outcome |
|---|---|---|---|
| R1 | none | Gate check: no second cached check, fxLevel or pending level change is missed (see above). | Confirmed; no change. |
| R2 | none | At effects level light the helper neither hangs (the `fxLevel === 'light'` arm short-circuits the product predicate) nor makes a Light test vacuous (those assert NO zoom, which at light is by design; the media wait still runs). | Confirmed; no change. |
| R3 | none | Every changed call site calls `motionOn` after `goto` and the `fx-` class assertion and before `instrument()` and the first click. Remaining `emulateMedia` calls in the three specs are `reduce` only (afterEach and the reduced-motion tests). No motion-expecting site missed. | Confirmed. |
| R4 | nit | The bug-report test (`popup-zoom-2944.spec.ts` ~432) and `page-zoom`'s `open()` do not assert the `fx-full` class before `motionOn`; if the level POST silently failed to apply, `motionOn` would short-circuit at light. Pre-existing, `setLevel` asserts 204 and the tests then assert a zoom, so it fails loudly, not vacuously. | Accepted. |
| R5 | info | Other WebKit-lane zoom specs (`settings-zoom-7449`, `self-order-popup-zoom-2972`) emulate media BEFORE `goto`, so their load-time list already matches; no race there. | No change. |

No real finding; nothing fixed by the reviewer.

Pre-flight: help topic n/a (test-only); reference docs n/a (no behaviour change); README n/a; i18n n/a; review record updated (this file); follow-up cards none.

## Verification
- Chromium: `PLAYWRIGHT_BROWSERS_PATH=/opt/pw-browsers npx playwright test --trace off tests/tree-pane-zoom-2943.spec.ts tests/page-zoom-2942.spec.ts tests/popup-zoom-2944.spec.ts --project=default`: 28 passed (1.4m), reviewer re-run; matches the Dev run.
- `guard-fixed-dates.sh` OK, `guard-private-repo-links.mjs` OK, `tsc --noEmit` no errors in the changed files.
- WebKit is not installed in this cloud session; the WebKit evidence comes from
  the PR's `webkit-phone` CI runs (the target is `tree-pane-zoom-2943`
  "back-to-back pane swaps keep the new zoom pinned origin" passing without a
  retry).

## Verdict
Approve. Merge once CI, including `webkit-phone`, is green.
