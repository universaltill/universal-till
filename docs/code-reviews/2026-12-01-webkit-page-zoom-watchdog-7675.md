# 2026-12-01 — page-zoom-2942 frozen tests outlive the 1 s VT watchdog on WebKit (ut-docs#7675)

Pre-flight: review record added (here); test-only change (`e2e/tests/page-zoom-2942.spec.ts`), no product code, no user-visible text, no `en.json` key, no help topic, no `reference/` page, README or ADR touched; no plan/price/platform/plugin surface.

## Root cause

#2848 (ut-docs#7451) put the `*-zoom-<n>.spec.ts` files into the `webkit-phone` lane. Two tests in `page-zoom-2942` freeze the page View Transition at `ready` (`instrument(page, freezeAt)`) and then make several Playwright round-trips before their checks. The shipped `UT.vtWatchdog` (`web/public/ut-motion.js`, ADR-0118) skips any transition still running 1000 ms after `ready`. On the slower WebKit runner those round-trips take longer than that, so the watchdog ended the frozen motion first:
- "Full: a menu tile tap grows…": no `transform` animation left in `getAnimations()`;
- "a mouse/touch tap mid-zoom…": `finished` already `resolved` before the tap.

The failure was intermittent: main's webkit-phone run on `2fc676c8`, after #2848, was green; it was red on `8df7f730` and `83111a36`. Reproduced in Chromium with the same two errors by adding a temporary 1.2 s pause after `ready`.

## Fix

`instrument()` with `freezeAt` set overrides `skipTransition` on that one ViewTransition instance. Before `ready` every skip goes through, so the 2000 ms backstop still works. After `ready`, only a skip made inside a `pointerdown` goes through: that is the tap-ends-the-motion path (ADR-0122 §7). Each test ends the frozen motion itself, by a tap or by calling `finish()`. Tests without a freeze are unchanged. The watchdog keeps its own coverage in `page-snapshot-no-jump-2496` and `page-slide-slow-swap-2496`.

## Review (Sonnet, independent; author Opus 5.5)

| # | Severity | Finding | Outcome |
|---|---|---|---|
| R1 | Low | The override also swallowed the 2000 ms pre-`ready` backstop, so a `ready` regression would surface as a poll timeout; the comment said "timer call only". | **Fixed:** gate on `ready` resolved; comment reworded. |
| R2 | Low | WebKit `touchscreen.tap` must produce a real `pointerdown` or the tap test cannot end the motion. | Evidence: webkit-phone CI already passed "a touch tap mid-zoom…" on retry (job 142897624692), including "the tap ended the motion". Confirm on this PR's webkit-phone run. |
| R3 | Nit | ADR citations unchecked by the reviewer. | ADR-0118 (watchdog) and ADR-0122 §7 (tap completes the zoom) are the ones the product code cites at those lines. |
| R4 | Nit | A frozen test that never taps or calls `finish()` stays frozen until its page closes. | Covered by the comment; each test has its own page. |

## Verification (personal)

- Red first: with a 1.2 s pause after `ready`, the unfixed spec fails all 3 frozen tests with the CI errors; with the fix, the same 3 tests pass (pause removed afterwards; `grep` confirms).
- `npx playwright test --project=default tests/page-zoom-2942.spec.ts --repeat-each=3 --retries=0`: 30/30 passed (Chromium).
- WebKit is not installed in this session; the PR's `webkit-phone` job is the WebKit run.
- Not in scope, both pass on retry: "no press (a scripted navigation)…" (`finished` pending 10 s) and `phone-orders-cards-3357` (WebKit console error from an XHR aborted by navigation). Filed as a follow-up card.

## Verdict

Approve.
