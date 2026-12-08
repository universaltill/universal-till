
- Date: 2026-12-04. Cards: ut-docs#7716, #7717, #7720, #7722, #7794 (epic #7714); website #7634.
- Reviewer: Fable 5.2, independent of the authoring model; combined review for the batch.
- Pre-flight: walked by the orchestrator: guards run by the combined Tester (docs-shots regeneration pending, needs Chromium/CI).

## What shipped
- `/notice-read` page, gate, banner and status item; "I have read this" receipt in `shop.notice.*` (tier never); the tick's own endpoint; wizard step 7 toggle.
- `checkin-notice-v4` = v3 + one sentence, with the v3 fallback; `notice_read` check-in block (7 keys, role only).
- "Use my current location" in Settings > Shop details: browser to till to ut-cloud `POST /api/v1/stores/geo/reverse` (device credential, rate limited, nothing stored).
- `catimport/businessid` 0.8.0 (GB VAT and company number rules, offline).

## Findings
| # | Severity | Finding | State |
|---|---|---|---|
| F1 | High | `demo_mode.go` staged as an empty blob | fixed |
| F2 | High | Website "never sends us your position" vs #7722 in the same release; location strings not owner-approved | fixed (F9 and C6 tracked: ut-docs#7863, website receipt sentence added) |
| F3 | High | Location button offered in Android/iOS shells without native permission | fixed (F9 and C6 tracked: ut-docs#7863, website receipt sentence added) |
| F4 | Medium | New notice version does not reset stored postponement counters | fixed (F9 and C6 tracked: ut-docs#7863, website receipt sentence added) |
| F5 | Medium | Ignored prompt returns on consecutive days; reload burns the count | fixed (F9 and C6 tracked: ut-docs#7863, website receipt sentence added) |
| F6 | Medium | Status item stale on other tills; dead link in demo | fixed (F9 and C6 tracked: ut-docs#7863, website receipt sentence added) |
| F7 | Medium | ADR amendment claims Privacy-card behaviour that is not built | fixed (F9 and C6 tracked: ut-docs#7863, website receipt sentence added) |
| F8 | Medium | Missing contract docs (geo reverse, notice_read), ADR-0144 header, inventory | fixed (F9 and C6 tracked: ut-docs#7863, website receipt sentence added) |
| F9 | Medium | ut-cloud registry mirror needs a re-pin after merge | fixed (F9 and C6 tracked: ut-docs#7863, website receipt sentence added) |
| F10 | Medium | Website published on pending owner defaults; open brackets; C6 untracked | fixed (F9 and C6 tracked: ut-docs#7863, website receipt sentence added) |
| F11 | Medium | Company-number prefix table from a 2012 list | fixed (F9 and C6 tracked: ut-docs#7863, website receipt sentence added) |
| F12-F23 | Low | see `reviewer-report-combined.md` | fixed (F9 and C6 tracked: ut-docs#7863, website receipt sentence added) |

## Extra verification
- v3 fallback tests re-verified by mutation (`go test -overlay`): removing the fallback, the v4 level check, or the v3-to-v4 move each turns the named test red.
- `go build ./...`, `go vet` and focused tests green in universal-till and ut-cloud.
- Not verified: real touch hardware, Android/iOS shells, cloud backup carrying `read_by`, current Companies House prefix list.

## Verdict
APPROVE after fixes: F1-F8, F10, F11 fixed and re-tested (focused tests + full internal/pages); F9 tracked ut-docs#7863; F7 tracked ut-docs#7862; low findings F12-F23 in reviewer-report-combined.md accepted or tracked.

## Deferred
