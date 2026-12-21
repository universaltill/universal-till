# Review — Find readers audit carries `source` (ut-docs#8228)

Date: 2026-12-15 · Card: ut-docs#8228 (complexity:easy, epic #8198, ADR-0260 §5) · Branch: `fix/8228-found-reader-audit-source`

## What shipped
- `POST /settings/card-readers/find`: the test-shop auto-add of the one online reader now audits `card_reader_added` with `source=auto` (ADR-0260 §5), like the page-open auto-add already did.
- `POST /settings/card-readers/found`: a manager's pick from the found list audits `source=manual`.
- Both keep `found: true`. All five `card_reader_added` sites now carry `source`.
- Tests: `TestFind_AutoAddAuditCarriesSourceAuto`, `TestFind_ManualPickAuditCarriesSourceManual` (helper `auditSources`; exactly one add row, exact source value, `found` kept).

## Verification
- Built by Sonnet; independent Tester + Reviewer: Opus 5.5, fresh context, in a separate worktree.
- TDD re-verified: with the fix reverted both tests fail (`got [{"found":true,...}]` with no `source`); restored, both pass.
- Mutation: swapping auto/manual between the two sites fails both tests.
- `go build ./...`, `go vet ./internal/pages/`, `gofmt -l`, `guard-data-access.sh`, `guard-fixed-dates.sh` clean; full `go test ./internal/pages/` passes (`-timeout 25m`, slow sandbox; default 600s timeout hit only by wall-clock).
- Backend only, no visible surface: no screenshots taken.

## Findings
- Low (accepted): a reader auto-added via Find is stored with row source `found` (`addFoundReader`) while its audit says `auto`; the page-open auto-add stores `auto` on both. The card asks for the audit value only; row source is unchanged on purpose.

Pre-flight: help topic n/a (audit field only, no shop-owner-visible change); reference page n/a (no doc lists audit fields); en.json n/a; README n/a; review record updated.

Verdict: approve.
