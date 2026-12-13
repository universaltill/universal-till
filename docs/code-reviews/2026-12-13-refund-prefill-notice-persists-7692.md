# Review: open-refund notices stay on screen (ut-docs#7692 follow-up)

Date: 2026-12-13. Lane `lane:cloud-41`. Merge-damage fix for universal-till#3027.

Pre-flight: template attribute + test only. No ADR, migration, i18n key, help prose or mirror change. Docs-shots surface hash refreshed (no rendered pixel changes: `Docs-Shots-Unchanged: true`).

## What changed

- #3027's two open-refund notices (`refund-open-prefilled`, `refund-open-unmatched`) are plain `.pos-notice info` blocks, and `app.js`'s `scheduleToastDismiss` removes every non-error `.pos-notice` without `data-reusable` about 2.5 s after load. So the explanation of the pre-filled form disappeared. Both now carry `data-reusable` (ut-docs#6154: never auto-removed).
- Found by a parallel run of the same routine on the duplicate draft universal-till#3028, whose UX gate caught it. #3027's Tester screenshots were taken before the sweep fired.

## Verification

- `TestRefundPage_OpenRefundNoticesAreNotAutoDismissed_7692`: red on main (both notices named), green with the attribute. `go test ./internal/pages/ -run 'OpenRefundNotices|7692|7104'` green; `guard-docs-shots.sh` green.

## Review

Opus 5.5, independent (the orchestrator wrote the two-line fix). See the PR for the verdict.
