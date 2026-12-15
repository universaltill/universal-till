# Review: park report archives the cloud refuses (ut-docs#8072)

- **Date:** 2026-12-10
- **Card:** universaltill/ut-docs#8072 (depends on #7556, done)
- **Branch:** `fix/8072-report-archive-park` (PR universaltill/universal-till#2976)
- **Roles:** BA, Architect (Opus brief), UX gate, Dev (Sonnet), Tester (separate Opus agent), Reviewer (Opus, independent of the Sonnet author). The first cycle stopped at its budget; the PR-sweep exception (#5153) finished it.
- **Pre-flight:** help topic `web/help/en/reports.md` updated (parked/not-main paragraph, join warning, Pending-count caveat, export next step); docs-shots regenerated (`make docs-shots`; manifest refreshed after merging main); four new `status.report_archive.*` keys in en.json with en.meta.json metadata (English only, ADR-0160); migration 146 appended, checksum pinned; `reference/` → ut-docs `reference/feature-switches.md` slot-guard line updated in the same session; README n/a; cloud mirror n/a (no file in `cloud-mirror-files.txt`); kiosk n/a.

## What shipped
- Migration 146 `report_archive.cloud_parked_at`, `cloud_parked_slot` (`''` = main-till slot).
- `internal/data`: `ListUnackedReportArchives(ctx, slot, limit)` leaves out rows parked under the current slot (NULL-safe `IS NOT ?`); `MarkReportArchiveParked`, `CountParkedReportArchives`.
- `internal/cloudsync` `pushReportArchives`: `409 content_conflict` parks the row (never deleted, acked or pruned) and moves on; `403 not_main_till` records `cloudsync.report_archive_not_main_at` and stops the round; cleared by a 2xx, a 409 content_conflict (the cloud got past its main check), a joined `till_id`, or mode `till`. Other codes unchanged. `statusError.Code` carries the envelope code for 403/409.
- Status chip (not_main > refused > parked), shown only to viewers with the `settings` permission, linking to Settings → Report retention.

## Findings
| # | Sev | Finding | Outcome |
|---|---|---|---|
| U1 | high (UX) | Not-main hint/help told the owner to join this till to the main till: a join replaces this till's data | Fixed: "make this till the main till on my.universaltill.com (Tills)", help warns that joining replaces what is on this till; test asserts the old wording is gone |
| U2 | medium (UX) | Chip shown to cashiers who cannot act on it | Fixed: `/ui/report-archive-chip` empty for viewers without `settings` (as the catalogue-sync chip); this also hides the 402 "refused" chip from cashiers (intended) |
| U3 | low (UX) | Retention card's Pending count still includes parked rows | Help caveat; the counts stay deferred to epic ut-docs#7502 |
| U4 | low (UX) | Parked hint had no next step | Points at the export on Settings → Report retention; verified `ArchivedReportsInRange` reads parked rows (no park/ack filter) |
| U5 | nit | `max_length` dropped from en.meta.json | Restored (100 on the plural key, 260 on hints) |
| T1 | medium (Tester, first cycle) | Slot-change clear test used a 200, so the 2xx clear hid the branch | Fixed: 503 |
| T2 | nit (Tester) | Chip template kept a dead `canManage` branch and a stale comment | Fixed |
| R1 | low | A 409 content_conflict on the main slot did not clear the not-main state: after the owner makes this till main, every pending row may 409 and the chip would keep saying "not the main till" | Fixed: clear on 409 content_conflict; new subtest red before, green after |
| R2 | low | "Make this till main on my." relies on ut-cloud `MAIN_HANDOVER_ENABLED` | Recorded in ut-docs `reference/feature-switches.md`: turn it on before `report_archive_slot_guard_enabled` goes on for real shops |
| R3 | nit | feature-switches.md line still said the till side was missing | Updated at close-out |

## Verification
- Mutation checks (Tester): removing the 409 park branch, the 403 not-main branch, or the settings gate each fails its named tests; tree restored byte-identical.
- `go test -race` cloudsync and data ok; `go test ./internal/pages/` ok (no race: the full race run exceeded 45 min in this container, report-archive tests pass under race); `go test ./internal/db/` ok without race (race run timed out on container load, no failing test; `TestShippedMigrations*` ok under race).
- Guards: i18n, i18n-meta, help-topics, compliance-claims, rtl-logical-css, data-access, fixed-dates, docs-shots (+ its _test) green; gofmt, go vet clean.
- Driven run (Tester, real till, login on, state seeded in SQLite): admin sees "Reports not uploaded: not the main till" and "3 reports kept on this till", both linking to `/settings#settings-retention`; a cashier gets no chip (200, empty body). Looked at 1280x800 and 1024x600, light theme, en. Not looked at: dark, RTL, de, phone.

## Verdict
Ship (switch `report_archive_slot_guard_enabled` stays OFF; owner flips it).
