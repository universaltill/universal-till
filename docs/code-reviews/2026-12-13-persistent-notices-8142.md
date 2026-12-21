# Code review: page-state notices no longer auto-dismiss (ut-docs#8142)

Date: 2026-12-13 · Branch: `fix/8142-persistent-notices` · Card: ut-docs#8142
(complexity:easy) · Lane: `lane:cloud-41`

## What shipped

- `web/public/app.js` `scheduleToastDismiss()` returns early for
  `.pos-notice[data-persist]`: an explicit opt-out for notices that describe
  the page's state rather than report an action. Before, every non-error,
  non-hidden, non-`data-reusable` notice was removed 2.5 s after load or any
  htmx swap.
- `renderNotice(el, level, text, persist)` (app.js and the catalog.html local
  copy) takes an optional `persist` flag that sets `data-persist`.
- Marked `data-persist`: shadow-documents banner (`index.html`), the refund
  screen's already-refunded, open-prefilled and open-unmatched notices
  (`refund.html`, the latter two moved off the borrowed `data-reusable` from
  #7692), the two fiscal-register due-soon notices, the import replica notice,
  the photo-import **preview** summary (`import_photos.go`), the voucher-import
  summary when a table of rejected rows follows it, and the catalogue's
  "this item has a photo" explanation.
- `#pay-live` gets `data-reusable`: card-reader-picker.js unhides it for 8 s
  and an htmx swap in that window used to delete the element, losing payment
  live status until reload.
- Kept as toasts (one-shot action feedback): resume-notice-banner,
  open-orders-notice, parked-orders toast, basket `toast-message`, the
  ADR-0176 notices/notifications toasts, photo-import done summary, clean
  voucher import, `httpx.RenderNotice`, shifts and hold notices.
- Guard: `internal/pages/notice_persist_8142_test.go`
  - `TestPageStateNotices_CarryDataPersist_8142`: every non-error
    `.pos-notice` in `web/ui/**` templates (hidden ones included) is keyed by
    id/`data-testid` and classified page state (must carry `data-persist` or
    `data-reusable`) or toast (must not); an unlisted or vanished notice fails.
  - `TestGoRenderedNotices_Classified_8142`: the same for `class="pos-notice`
    literals in non-test `internal/**/*.go`.
  - `TestScheduleToastDismiss_SkipsDataPersist_8142`: pins the early return.
  - `TestRefundPage_OpenRefundNoticesAreNotAutoDismissed_7692` removed; its
    two notices are in the persist list, so coverage is kept.
- e2e `e2e/tests/notice-persist-8142.spec.ts`: the already-refunded notice is
  visible 3 s after load; an injected plain notice is removed while an
  injected `data-persist` one stays.
- Docs: `docs/sale-screen-notifications.md` documents `data-persist` vs
  `data-reusable` and what each test covers (JS-built notices are not scanned;
  callers use `renderNotice`'s `persist`).
- `web/help/img/manifest.json`: docs-shots surface hash refreshed with
  `scripts/ci/update-docs-shots-surface-hash.sh`; pixel-neutral (the changed
  notices are not in any shot state, and shots are taken inside 2.5 s anyway),
  hence the `Docs-Shots-Unchanged: true` trailer.

## Review

Author: Sonnet 5.5 (Dev agent). Independent reviewer: Opus 5.5 (fresh
context). One round; fixes re-verified by the orchestrator.

| # | Severity | Finding | Outcome |
|---|---|---|---|
| M1 | Medium | Page-state notices built in Go/JS (photo-import preview, catalogue photo explanation, voucher summary over rejected rows) still vanished; guard only scanned templates; `renderNotice` could not opt out | Fixed: `data-persist` on each, `persist` arg, Go-literal scan test, doc wording |
| M2 | Medium | Guard skipped `hidden` notices; `#pay-live` unhidden by JS then deleted by a later swap (pre-existing) | Fixed: `data-reusable` on `#pay-live`; hidden notices now classified |
| L1 | Low | `anon-N` keys brittle, `rune('0'+i)` breaks at 10 | Fixed: `data-testid` on unnamed notices, key by id/testid |
| L2 | Low | `data-persist` substring match would accept `data-persistent` | Fixed: attribute-exact regex |
| L3 | Low | e2e drives only the refund notice; banner/other notices pinned by Go test | Accepted: shadow-till config not seedable in the harness |
| L4 | Low | No help topic describes this | Accepted: no shop-owner-visible flow changed beyond notices staying readable |

## Verification

- Tester (separate Sonnet agent), round 1: mutation checks (app.js early
  return removed → Go test + both e2e fail; `data-persist` removed from
  refund-already-refunded → guard + e2e fail); new e2e 2/2 and 13/13 existing
  refund e2e specs pass (Chromium); real driven till: refund page with
  `?notice=already_refunded`, notice still shown at 3.5 s (screenshot read);
  `go test ./internal/pages/` ok (579 s); golangci-lint 0 issues; guards
  i18n, i18n-meta, no-showmodal, no-native-confirm, rtl-logical-css,
  fixed-dates, docs-shots, help-topics, help-drift, compliance-claims,
  ci-tests-sandboxed exit 0.
- Fix round: `-run 8142` ok; mutation (photo-import preview without
  `data-persist` → `TestGoRenderedNotices_Classified_8142` fails); full
  `internal/pages` re-run after the fix round: only
  `TestItemsRail_SwitchOffIsByteIdenticalToMain` failed, its catalog.html
  goldens differing by exactly the `renderNotice` `persist` change; goldens
  regenerated (`UPDATE_ITEMS_DEMOTION_GOLDEN=1`, diff reviewed), test green; gofmt, vet,
  golangci-lint clean; guards i18n, rtl, docs-shots pass.
- Not checked: dark/RTL/German renders, 10-inch/kiosk sizes, webkit lane.

Pre-flight: web/help topic n/a (no flow or screen changed; notices simply stay
readable) · docs-shots updated (hash only, pixel-neutral) · reference page
updated (`docs/sale-screen-notifications.md`) · README n/a · en.json n/a (no
new strings) · review record this file · follow-ups none.

## Verdict

Approved after the fix round. Nothing deferred.
