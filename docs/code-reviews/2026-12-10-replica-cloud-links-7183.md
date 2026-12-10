# Review: replicas mirror the main till's cloud_links (ut-docs#7183)

- **Date:** 2026-12-10
- **Card:** universaltill/ut-docs#7183 (docs-first: ut-docs PR #8085, ADR-0162 §4 amendment)
- **Branch:** `fix/7183-replica-cloud-links` (PR universaltill/universal-till#2981)
- **Roles:** BA, Architect (Opus), Dev (Sonnet), Tester (Opus, separate agent), Reviewer round 1 (Opus), Dev fix pass (Sonnet), Reviewer round 2 (Opus, scoped to the fixes, independent of the Sonnet author). The first cycle stopped at its budget; the PR-sweep exception (#5153) finished it.
- **Pre-flight:** help topic n/a (background LAN sync, nothing a shop owner sees or does); en.json n/a (no new strings); migration 147 appended, checksum pinned in `shipped_migrations_test.go`; `docs/data-model.md` updated; ut-docs ADR-0162 amended + `architecture/lan-sync.md` updated (PR #8085); README n/a; cloud mirror n/a (no file in `cloud-mirror-files.txt`); auth exempt list updated with its pin test.

## What shipped
- Main till serves `GET /api/sync/cloud-links?have=<fp>` (bearer-authed via `syncTill`, exempt from session auth; 409 from a replica). Rows: entity, cloud_id, local_id, version, base.
- Replicas fetch the links before the admin GET and apply them after the admin apply (`SyncCloudLinksRepo.Apply`: validated, chunks of 500, replica check per chunk; deletes, then re-points as delete+insert, then upserts).
- Migration 147: one-row `cloud_links_sync_version` counter, bumped by triggers only on travelling columns.
- The main's link watch also nudges `admin` when that counter moves.

## Findings
| # | Sev | Finding | Outcome |
|---|---|---|---|
| F1 | high | `/api/sync/cloud-links` missing from the auth middleware's exempt list: every replica 401'd on a real till | Fixed + `TestSyncPullPathsAreExempt` (red before, green after; re-verified by round-2 reviewer) |
| F2 | medium | An older main answers 401 (middleware), not 404, so upgraded replicas logged ERROR every tick | Fixed: 401 quiet like 404 (a bad bearer is still logged by the admin GET in the same tick); T13 table 401/404/500, re-verified red/green |
| F3 | medium | A link-only change did not nudge linked replicas (up to 5 min) | Fixed: watch reads `cloud_links_sync_version`; `TestSyncLink_CloudLinksOnlyChangeNudgesAdmin_7183` re-verified red/green |
| F4 | medium (docs) | lan-sync.md bullet split the plugin bullet | Fixed in ut-docs#8085 |
| F5 | low | Full bundle re-sent on each change, no size cap | Accepted; follow-up noted on the card |
| F6 | low | A tick against an unreachable main costs two timeouts | Accepted; follow-up noted on the card |
| F7 | low | A promote between chunks could leave two links to one local id | Fixed: deletes and re-points before upserts; `TestApplyCloudLinks_NoDuplicateLocalIDBetweenChunks_7183` re-verified red/green |
| F8 | nit | ADR quoted code text as §4 | Fixed in ut-docs#8085 |
| L1 | low (round 2) | Hello carries no cloud-links cursor: a replica disconnected during a link-only change converges at its 5-min poll | Accepted; documented in ADR §4 item 3 and lan-sync.md |
| L2 | low (round 2) | With >500 ops, a promote between a re-point's delete and reinsert leaves that cloud id unlinked → one duplicate create | Accepted (residual class of ADR §5); documented |
| N1 | nit (round 2) | An invalid incoming row keeps the old link, a valid one may then share its local id | ADR wording qualified to "a valid bundle" (the main never serves two links per local id) |
| N2 | nit (round 2) | Re-pointed link also restarts at gen 0, docs said only new | Docs updated |

## Verification
- Tester (first cycle): 17 mutations, 16 caught at once; M14 caught after strengthening T2. Driven run on a real binary: 401/200/unchanged/409 as designed. Two live tills through join+promote were not driven.
- Round 2: every TDD claim of the fix pass re-run by the reviewer in an isolated worktree (fix reverted → red with the claimed message → restored → green).
- gofmt, go build, go vet (auth, data, pages), golangci-lint (0 issues), `guard-data-access.sh` green; `go test -race` auth + data, pages `-race -run '7183|LinkAdminWatch|SyncLink_|SyncPull'`, catalogpull ok.

## Verdict
Ship.
