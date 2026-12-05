# Review — Settings: Privacy card shown inside another section after the subscription refresh (ut-docs#7900)

Date: 2026-12-05 · Lane: lane:cloud-41 · Complexity: medium · Built by Sonnet, reviewed by Opus 5.5 (independent subagent), tested by a separate Tester subagent.

## What shipped
- `web/ui/pages/settings.html` (two-pane settings script):
  - `rebindSwappedCards()` on `htmx:afterSettle` (and `htmx:oobAfterSwap`): a top-level card that an htmx swap replaced
    (the hidden `registration-refresh` span swaps `#settings-privacy` out of band) is re-bound in `navItems`, `cards` and
    `cardById` to the connected node of the same id; its shop-type tag is restored; the hidden state is re-applied from
    `current` without calling `showSection` (no `ut:section-shown`, no focus move, no `has-selection` change).
  - `applyCardTag(item)` factored out of the initial build.
  - Search: the index is dropped on a rebind and on-screen results are re-rendered from a fresh index; the tree click handler
    builds the index if it is null before `revealHit` (also closes the same hole after `ut:region-refreshed`).
- `e2e/tests/settings-privacy-oob-7900.spec.ts`: swap while Display is current (Privacy stays hidden, Display stays current,
  no hash change, nav then opens the fresh card and back); swap while Privacy is current (stays visible); search hit tapped
  after a swap lands in the live card with a clean console; a template-tagged card keeps exactly one tag after a swap.

Root cause: the script captured card nodes once at load; the oob swap replaced `#settings-privacy`, so the fresh node had no
`settings-section-hidden` and the nav toggled a detached node.

## Findings
| id | severity | finding | outcome |
|---|---|---|---|
| M1 | medium | after the rebind reset the search index, tapping a hit listed before the swap threw `TypeError` (null index) | fixed: results re-rendered on rebind; click handler builds a null index (Tester found it too) |
| L1 | low | spec test 3 did not exercise AC5 (passed on unfixed code) | fixed: searches before the swap, taps the hit after; red on 8ad7c3073 (`toHaveCount(1)` received 0), green with the fix |
| L2 | low | 15 s `waitForResponse` budget (incl. the 4 s hx delay) could flake on a busy runner | fixed: 30 s |
| N1 | nit | `oobAfterSwap` listener not strictly needed | kept (idempotent; closes the ~20 ms pre-settle window), comment says `afterSettle` is the one that matters |
| N2 | nit | AC4 (tag restored) untested | fixed: tag test added (guards, passed before the fix too) |
| N3 | nit | the hidden-state loop runs on every settle (status poll) | accepted: cheap, enforces the same only-current-card rule as `showSection` |

## Verification
- TDD re-verified by the reviewer in its own worktree: settings.html reverted to origin/main → test 1 fails
  (`#settings-privacy` expected hidden, received visible); restored → green. Round 2 red→green per L1 above.
- htmx 1.9.12 semantics checked in the vendored file: old attributes copied onto the new node, restored with `afterSettle`
  in the same task, so the #7862 notice observer never sees a swapped hidden card as visible; privacy-notice-shown-7862 green.
- Specs green: settings-privacy-oob-7900 (8/8, repeat-each=2), privacy-notice-shown-7862, settings-two-pane-1960,
  settings-categories-3090, template-matrix-ui-6332, registration-card-paid-4285 (one single-run flake, passed on 3 reruns and
  with the fix stashed: pre-existing).
- Tester looked at /settings#settings-display after a real swap at 1024x600 and 360x740 in en and fa (RTL), the narrow
  list-first view, search active during the swap, the landing grid during the swap; not looked at: dark theme, 800x480,
  German, WebKit, a real subscription-chip event (fired by script).
- `gofmt -l .`, `go build ./...`, `go test ./internal/pages -run Settings`; guards i18n, i18n-meta, rtl-logical-css,
  no-showmodal, no-native-confirm, fixed-dates, help-topics, help-drift, compliance-claims, competitor-naming,
  mail-addresses: clean. Full `go test ./...`, lint and the full e2e suite: CI.

Pre-flight: web/help topic n/a (a layout bug fix; no described behaviour changed) · en.json/en.meta.json n/a (no new strings) · reference/ n/a · README n/a · ADR n/a · review record updated (this file).

## Verdict
Approve after M1 (fixed). No deferred items.
