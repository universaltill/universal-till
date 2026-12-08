# Review: the Privacy card marks the check-in notice shown only when it is on screen (ut-docs#7862)

- **Date:** 2026-12-05
- **Branch:** `fix/7862-privacy-card-shown-on-screen`, with the ut-docs companion `docs/7862-privacy-card-shown`
- **Author:** Dev subagent (Sonnet). **Reviewer:** an independent subagent (Opus), a different model from the author.
- **Complexity:** easy. The privacy evidence matters, but no money or data is at risk, so there was one review pass.

## What shipped

ADR-0238 amendment 2026-12-04 and legal record M8 say the notice counts as shown only when the
Privacy section is on screen. Before this change, `registrationCardView` marked it shown on every
server render of `/settings` that a manager made.

- **No mark on render:** `registrationCardView` no longer calls `enroll.MarkNoticeShown`.
- **New route, `POST /api/settings/privacy/notice-shown`:**
  - It requires a same-origin request (`sameOriginRequest`) and the settings permission (`canPerform`). Otherwise it returns 403, with no PIN prompt. This is the same gate as `POST /ui/delivery/sound`.
  - It accepts only the current `enroll.NoticeVersion` and returns 400 for any other version.
  - It is idempotent, returns 204, and is denied in demo mode.
- **`settings.html`:**
  - An IntersectionObserver watches the notice's heading inside `#settings-privacy` and marks the notice once at least half the heading is visible.
  - It sends one POST per page load, and watches again after the out-of-band refresh swap.
  - A 4xx response is final. A 5xx response or a lost request tries again after the next htmx settle.
- **Help `claim.md`:** the sentence about the status-bar link is corrected.
- **Screenshots:** `make docs-shots` was run on the branch after merging `main`.

## Findings

| # | Sev | Finding | Outcome |
|---|---|---|---|
| R1 | low | With the default observer threshold of 0, a one-pixel sliver of the notice at the edge of the viewport counted as "on screen". | Fixed. The first attempt, `threshold: 0.25` on the whole block, made the phone e2e fail: at 360x740 the block is more than four screens tall, so 25% of it never shows. The observer now watches the notice's `<h4>` at `threshold: 0.5`. All 3 e2e tests pass. |
| R2 | low | Retry did not match its comment. A 400 (a stale version after a self-update) re-POSTed on every htmx settle. | Fixed. 4xx is final; 5xx or a network failure resets `sent`, and the comment now says retries happen after the next htmx settle, never in a tight loop while offline. |
| R3 | nit | Boosted navigation to `/settings` re-runs the inline script, so `htmx:afterSettle` listeners pile up. | Accepted. The `hashchange` listener in the same file already follows this pattern, and the server is idempotent. |
| R4 | nit | `TestPrivacyCardObservesItsOwnNotice_7862` only checks for strings in the template. | Accepted. The e2e spec covers the script's behaviour. |
| D1 | info | After the full regeneration, about 40 manual screenshots show the "Please read what your till tells Universal Till" reminder banner. | Not caused by this change. The last full regeneration on `main` (7e3f703c, 11:47) came before the notice-read gate landed (8ccf5198, 15:38, ut-docs#7716), which is what shows the banner on a till with no receipt. Follow-up on epic ut-docs#7714: the docs-shots harness should take its screenshots on a till that holds a receipt. |

## Verification

- **Reviewer:** `go build ./...` and `go vet ./internal/pages/` were clean. `go test ./internal/pages/ -run 'Registration|Privacy|Notice|Demo'` passed.
- **TDD re-verified** by the reviewer: with the production files reverted, 5 tests fail with the expected errors (mark on render, 404 for the missing route), and they pass again once the files are restored.
- **After the fixes (orchestrator):**
  - e2e `privacy-notice-shown-7862.spec.ts`: 3 passed.
  - The same Go tests pass.
  - `guard-docs-shots` reports fresh, and the i18n, RTL, showModal, native-confirm, help-topics and WIP guards are clean.
- **Earlier, from the Tester (Opus):**
  - A driven run with auth on: a cashier gets 403 with no prompt, the landing grid sends 0 POSTs, and Privacy sends 1.
  - Targeted mutations turn the tests red.

Pre-flight: help topic `claim.md` updated; `make docs-shots` updated; ut-docs ADR-0238 and legal M8 updated (ut-docs PR `docs/7862-privacy-card-shown`); `en.json` n/a (no new keys); README n/a (no claim changed); review record is this file.

**Verdict:** approve, with R1 and R2 fixed.
