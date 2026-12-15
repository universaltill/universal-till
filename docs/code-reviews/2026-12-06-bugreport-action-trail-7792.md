# Review: bug report action trail, slice 1 (ut-docs#7792)

Date: 2026-12-06 · Lane: `lane:cloud-41` · Author: Sonnet (Dev + fix round) · Reviewer: Opus 5.5 (independent, fresh context) · Tester: Sonnet (separate agent)

Pre-flight: till user-visible behaviour → `web/help/en/bug-reporting.md` updated; docs-shots n/a (the panel is not in the docs-shots set; the change adds one checkbox row); `reference/app-data-inventory.md` D26 + `reference/app-data-store-forms.md` rows updated (ut-docs PR); new `en.json` keys → `en.meta.json` updated (English only, ADR-0160); README n/a (no feature list entry for bug-report attachments); no ADR (ADR-0242 d1 already decides the trail); follow-ups → epic checklist lines on ut-docs#7792.

## What changed
- New `internal/actiontrail`: a 50-entry process-wide ring of server-side request records (UTC time, method, ServeMux route pattern, page/call kind, status, duration, sanitised `HX-Trigger`/`HX-Trigger-Name` ids, LAN flag). Never the raw path, query, body, headers or cookies.
- Middleware wraps the mux directly (`internal/pages/init.go`) so `r.Pattern` is visible; polls are skipped via the newly exported `auth.IsBackgroundRequest` (same classifier as the auth `touch`, kept complete by `TestEveryPollerIsClassified`) plus static/LAN/report routes.
- The bug report panel gets a ticked-by-default box "Attach recent steps on this till"; `include_activity=0` leaves `Meta.ActionTrail` out of the bundle. The draft keeps an untick across a full reload.
- Upload: trail entries ride the existing `logs` field as `RFC3339\taction\t<line>` lines merged with the warn/error lines, oldest first, each through `logging.Redact`. No ut-cloud change (verified: `logs` is a re-redacted `[]string`, no line cap, 32 MiB body cap, never posted to the GitHub issue).

## Findings (Opus round 1) and disposition
| # | Sev | Finding | Disposition |
|---|---|---|---|
| H1 | High | `kind` read Content-Type before net/http sniffs it → real pages always "call"; test set the header by hand (false pass) | Fixed: sniff the first ≤512 written bytes; Tester's red sniff test now green |
| M1 | Med | Ring is till-wide (other operators/devices/kiosk) but the label said "my steps" | Fixed: wording "on this till (by anyone)" in label, hint, help and D26 rows |
| M2 | Med | Untick lost on full reload mid-draft | Fixed: stored in draft meta, restored; reset re-ticks (L4) |
| M3 | Med | No e2e for untick → `include_activity=0` | Added 4 specs in `e2e/tests/bugreport-panel.spec.ts` (not run locally: no Playwright here; CI runs them) |
| L1/L3 | Low | No `Flush`; 1xx treated as final | Fixed |
| L2 | Low | Panic recorded 500 even after a 200 | Fixed: written status kept. The fix round's `recover()`+re-panic lost the original stack for `recoverMiddleware`'s log; replaced by a plain deferred record with no recover (orchestrator follow-up, test asserts the panic still propagates) |
| L5 | Low | Admin shows old tills' logs newest-first, new tills' oldest-first | Accepted: lines carry timestamps; the admin timeline slice will sort |
| L6 | Low | Vacuous redaction assertion | Fixed: removed; dropping `Redact` fails the remaining test |
| L7 | Low | Unsynchronised `Default` swap in tests | Fixed: `SwapDefaultForTest` under the mutex |
| L8 | Low | `lan` = non-loopback only | Accepted for slice 1 |
| T2 | Low | Unknown URL recorded as "/" | Fixed: 404 on catch-all → `(unmatched)` |
| T3-5 | — | Goldens (items_demotion_off, salon) and `TestAutoRetireToggleRoute`'s page-wide "checked" assertion | Goldens regenerated (diff = checkbox row, hint, JS only); assertion scoped to the auto-retire form |

## Verification
- TDD: each new test seen red first (Dev notes `ut-docs temp/7792/dev.md`). Tester mutation checks: breaking ID sanitising, route pattern, panic path and page kind each turned a test red.
- Tester driven run (real till binary): `action_trail` in meta.json held route patterns only, sanitised trigger ids, no ids or query values; `include_activity=0` → no trail; missing field → trail. Panel at 1024x600 light: box ticked and legible. Not driven: RTL (no fa pack in the dev build), dark, real click-through submit.
- Gates: gofmt, build, vet, golangci-lint 0 issues, `-race` on actiontrail/auth/cloudsync/issuereport, guards i18n, i18n-meta, rtl-logical-css, help-topics, no-native-confirm, fixed-dates; ut-docs `guard-store-listings.sh`.

## Deferred (lines on ut-docs#7792)
Cloud structured field + admin timeline; client-side click/label capture and background jobs; till-state block; logs untick; per-device trail. Store-disclosure (D26) needs owner/Legal sign-off before the next store release.
