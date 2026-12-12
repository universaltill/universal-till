# Review — the PIN dialog leaves status, Lock and exit reachable on a phone (ut-docs#8130)

- **Date:** 2026-12-12
- **Branch / PR:** `fix/8130-pin-dialog-status-row` (universal-till)
- **Docs:** none needed. This is a CSS-only fix that follows the #ut-confirm precedent (ut-docs#6131, #6118) and CLAUDE.md Offline-first. No ADR, no wording change.
- **Built by:** Sonnet 5.5 (Dev). BA, Architect and UX by Opus 5.5.
- **Reviewed by:** Opus 5.5, one round. The reviewer model differs from the author's.
- **Tested by:** Opus 5.5 (separate agent): PASS.

Pre-flight: help topic n/a (the flow and its wording are unchanged, and no docs-shot shows the prompt at 360px); `reference/` page n/a (optional one-liner in ut-docs `reference/list-and-dialog-pattern.md` not required); `en.json`/`en.meta.json` n/a (no strings); README n/a; ADR n/a (established pattern); cloud mirror n/a (`app.css` and e2e are not in `cloud-mirror-files.txt`); follow-ups → deferred items below.

## What shipped

The manager/own-PIN prompt (`#elevation-modal`, `.show()` over `#ut-scrim`) sat at 8vh with no height cap and no phone rule.

- At 360px it covered the 56px top bar (☰, the only way to reach Lock and exit) and, on Users, the full-screen `#user-dialog` head row (connection chip, Lock, exit; #2099/#6125).
- `web/public/app.css`:
  - **Base rule (every width):** the prompt is capped above the measured status row (`--phone-sb-h`, with a `vh` fallback before `dvh`). It gets `overflow-y: auto` and `overscroll-behavior: contain`.
  - **At <=480px, plain pages:** the prompt starts under the top bar and is capped above the status row.
  - **At <=480px, over a `.record-dialog` or `.dialog-beside-chrome`:** the prompt is anchored to the bottom above the status row, as #ut-confirm is (#6131), with an OSK variant above the OSK band.
  - **At <=480px, on Sell (reviewer fix, R1):** the prompt is also capped above the pay bar.
- `showModal()` is not used anywhere. Logical properties only.
- **E2E:** new `prompt-status-row-8130.spec.ts`, added to `AUTH_ONLY_SPECS` because it logs a cashier in with the PIN pad, as `pin-dialog-above-osk-5304` does. It covers:
  - 360x640: Sell and /help, ☰ → Lock logs out, a long summary scrolls with Approve reachable, the OSK, RTL;
  - 1024x600: the status bar and the rail Lock;
  - 360x568: Sell and /help (reviewer addition).
- `users-elevation-dialog-7495.spec.ts` gains 360x640, head-row clear and hit-target checks, and an OSK-open check at <=480px.

## Findings

| # | Sev | Finding | Outcome |
|---|---|---|---|
| R1 | Medium | On the phone sale screen the status row is `position: fixed; bottom: var(--phone-bar-h)`, so it sits above the pay bar, not at the bottom edge. The phone cap only subtracted `--phone-sb-h`. Probe: at 360x568 a tall prompt (long summary) ended at 524px over the row at 463-490px, and `elementFromPoint` on the row returned the prompt. At 360x640 the cap allowed a bottom of about 597px against a row at 535px, so a long German summary plus the wrong-PIN line could cover it. The Dev tests checked Sell only with a short prompt. | **Fixed:** `body.sale-screen:not(.pos-sheet-open):not(.osk-padded) #elevation-modal` also subtracts `--phone-bar-h`. Specificity is (1,3,1) and the rule sits before the over-record-dialog rule, so that rule still wins on a tie. It does not apply with the OSK (the #6118 cap holds) or in the open sheet (the row is at the edge there). New tests: "sale page: a tall prompt ends above the status row over the pay bar" (360x640) and the 360x568 `/` case. With the rule reverted both fail (`Expected: false, Received: true`); restored, both pass. |
| R2 | Low | Tester's surviving mutant M5 (dropping the <=480px `max-block-size`) was uncovered: only heights under about 600px depend on it. | **Fixed:** the 360x568 `/help` case. Re-verified that it fails with M5 applied and passes when restored. |
| R3 | Low | The over-record-dialog cap leaves about 0.46rem of slack above the measured 10.04rem head, minus `env(safe-area-inset-bottom)`. On an iPhone with a home indicator, a tall prompt could touch the head's bottom edge. | **Accepted:** the same 11rem constant as the reviewed #ut-confirm rule (#6131), so both prompts behave alike. Real iOS was not available. |
| R4 | Info | Cascade checked against the OSK rules. | **No change needed.** The plain phone rule (1,0,0) loses to `body.osk-padded #elevation-modal[open]` (1,2,1) and to the later phone #6118 rule (1,2,1). The record-dialog rules are (1,3,1) and (1,4,2). The sticky `.modifier-actions` still works because the prompt stays the scroll container. `--phone-sb-h` is measured at every width (`measureBar` runs on DOMContentLoaded, resize and statusbar mutations). |
| R5 | Info | Landscape and tablet probes. | **No change needed.** Long summary injected; prompt top-bottom, status bar top: 640x360 29-313 (bar 330); 844x390 31-343 (bar 360); 600x1024 82-977 (bar 994); 1024x600 48-553 (bar 570). In every case the status bar is the hit target and Approve is reachable. |
| R6 | Info | Test hygiene. | **No change needed.** No fixed sleeps, port literals or fixed dates (`guard-fixed-dates` rc=0); uses `expect.poll` and a `Date.now()`-suffixed username. The two `page.screenshot` calls write under `test-results/` (gitignored). |

## Extra verification

- **Tester (before review):**
  - Red without the fix: 5 failed, 2 passed (the OSK test and 7495 at 1024 stay green by design).
  - Green: 8/8.
  - Mutations M1–M6: 5 killed, M5 survived (now killed, R2).
  - Visual attestation by eye at 360 en/ar and 1024 en, over `#user-dialog` and on plain pages: the head row and the top bar stay clear, the status row is visible, Confirm is visible, and RTL mirrors.
  - 66 neighbour tests passed; CSS, dialog, e2e and content guards rc=0; `gofmt` and `go build` clean.
- **Reviewer:**
  - Re-ran both specs on the WIP commit (8/8).
  - Probed 360x568, 640x360, 844x390, 600x1024 and 1024x600 on Sell and /help (found R1).
  - After the fixes: the 8130 and 7495 specs plus 5304, 6118 and prompt-timeout-pin-5335 all pass (25 passed).
  - Red/green re-verified for R1 and R2 (see table).
  - Guards rc=0: `guard-rtl-logical-css`, `guard-no-showmodal`, `guard-fixed-dates`, `guard-e2e-no-browser`, `guard-e2e-till-cleanup`.
- Not verifiable here: a real Pi touchscreen, iOS Safari safe-area, dark theme, and German at full length (only the injected long summary was tested).

## Verdict

**Approve after fixes.** R1 and R2 are fixed in place and red/green verified; R3 is accepted to match the #6131 precedent.

## Deferred

- Follow-up, filed as a checklist line on epic ut-docs#7175 (under a day, ut-docs#6301): `#hold-modal`, `#pfand-modal` and `#confirm-modal` use the same `inset-block-start: 8vh` frame with no phone rule and no status-row cap. They likely cover ☰ and the status row at 360px the same way.
- Pre-existing, seen while probing and not caused by this change: in short landscape (640x360, 844x390), on /help the rail's Lock is laid out below the viewport (y 414-462), so it is not a hit target without scrolling the rail. Check whether the rail scrolls while `#ut-scrim` is on; filed as a checklist line on epic ut-docs#7175 to check.

## CI follow-ups (after the PR opened)

- `build`: `guard-docs-shots` reported `web/public/app.css` changed since the manual's screenshots. Every changed rule is scoped to `#elevation-modal`, which no docs-shot opens, so the surface record was refreshed with `scripts/ci/update-docs-shots-surface-hash.sh` (`Docs-Shots-Unchanged: true`) instead of regenerating the screenshots.
- `playwright (fixed-server)`: the spec was first named `elevation-prompt-…`, which sorts before `login.spec.ts` in the shared fresh-install `auth` project, so its first-boot setup ran before `login.spec.ts` expected a brand-new till (and `nav-rail-svg-icons-lock-1423` followed). Renamed to `prompt-status-row-8130.spec.ts`, as the config's own comment above `AUTH_ONLY_SPECS` requires.
