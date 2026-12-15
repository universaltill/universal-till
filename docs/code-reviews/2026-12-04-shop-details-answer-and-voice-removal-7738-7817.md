# Review: till shop-details cloud answer (#7738) and voice recording removal (#7817)

- Date: 2026-12-04. Cards: ut-docs#7738 (shop details answer) + ut-docs#7817 (voice recording removal, ADR-0242). Reviewer: one combined Reviewer (Sonnet 5.5, a different agent from the Dev); no second-model pass was run, so a Fable/Opus read is still advisable for the cloud intake path before merge.
- Scope: staged, uncommitted diff of the batch worktree. Dev notes: temp/fast-1203/dev-notes-merge-*.md; Tester: temp/fast-1203/tester-combined.md (PASS, docs-shots failed on macOS font pins).

## Verdict
**APPROVE.** No blocker. Two items deferred (help screenshots, 413 retry nuance).

## What shipped
- #7738: `internal/shopdetails/answer.go` (digest + lenient answer classifier), `cloudsync` records the answer on the main till only, Settings card shows shared / held_older / sent / not_collected / pending; any edit clears the stored answer.
- #7817: voice recorder UI, `audio` upload part, `SentReport.HadAudio` removed; stale IndexedDB voice drafts deleted once; typed note required; a final cloud refusal (400/413/422) marks the bundle `rejected` and stops re-posting it; My reports shows it failing with its own reason. #7815 (contact email) was stripped out of this branch.

## Findings
| # | Sev | Finding | Status |
|---|---|---|---|
| 1 | info | "Shared with Universal Till" shows only when state=stored AND the answer digest equals the digest of the block the till would send now. Stale, missing, malformed or unknown answers fall to pending/sent. Verified by reading shopDetailsCloudStatus + ClassifyAnswer and by the Tester's seeded matrix. | OK |
| 2 | info | No data deleted: `had_audio` column stays, old bundles with audio.* stay until Discard/prune, old rows readable, `transcribing` shown as Received. | OK |
| 3 | low | Final refusal handling: only 400/413/422 are final; 401/403/404/408/409/429/5xx keep retrying. Cloud 400s on this route are all deterministic for the same bytes (missing note, bad report id, control characters, malformed multipart); store_id cannot be empty because CredentialsComplete gates the post. A 413 from an ingress with a smaller body limit than the app could in theory heal later; accepted, the bundle stays on disk and visible, Discard is available. | accepted |
| 4 | info | TDD re-verified: neutralising isFinalRejection makes TestUploadPendingStopsRetryingFinalRejection FAIL; restored, package passes. | OK |
| 5 | low | Help screenshots web/help/img/*/bug-reporting.png still show the voice button (docs-shots needs the Linux font stack). | deferred: regenerate in CI/Linux before merge or a follow-up card |
| 6 | low | New status_* texts (shared/held_older/sent/not_collected/pending) are not verbatim from the legal record s.6a-6d; they state what the cloud holds. | owner/legal OK recommended |
| 7 | info | ar/fa/tr bug-reporting.md only drop the voice sentences (no new translated copy); kept, they would otherwise promise a removed feature. en.json: English + en.meta.json only. | accepted |
| 8 | info | Left alone by design: Info.plist NSMicrophoneUsageDescription (ADR-0242 d8, later store build), historical specs/code-reviews, other-locale voice keys (Weblate). | accepted |

## Extra verification
go build ./..., go test of shopdetails, issuereport, cloudsync, data re-run green by the Reviewer; full gate was run by the Dev (gofmt, vet, golangci-lint 0 issues, guards, all packages). Tester drove the panel and card in a real browser at 1024x600 and 360x740.

Pre-flight: Till user-visible behaviour: help topics updated (bug-reporting, my-reports, shop-details), screenshots deferred (finding 5); reference/ page n/a (contracts live in ut-docs, updated); README n/a (no mention); en.json keys: en.meta.json updated; ADR: ADR-0242 + ADR-0022 amend + ADR-0238 d7 note, index updated; review record: this file.

## Deferred
- Regenerate bug-reporting help screenshots on Linux.
- Owner/legal sign-off on the new status_* texts.
- Dark-theme, RTL and kiosk-size passes of the panel were not driven.
