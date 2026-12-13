# Review: one wait, not two, against an unreachable main till (ut-docs#8088 F6)

- **Date:** 2026-12-12
- **Card:** universaltill/ut-docs#8088, item F6 (accepted low finding of the #7183 review, `2026-12-10-replica-cloud-links-7183.md`). F5 (bundle size) stays open on the card.
- **Branch:** `fix/8088-pull-tick-unreachable-main`
- **Roles:** routine `:41` (`lane:cloud-41`). Dev and test-first by the orchestrator (Opus 5.5) `[no-subagent: one production file, one function signature, the test written and seen red first]`. Independent review by Fable 5.2 in a separate agent.
- **Pre-flight:** help topic n/a (background LAN sync, nothing a shop owner sees or does); en.json n/a (no new strings, log text only); migration n/a; `docs/data-model.md` updated (the cloud-links sentence); ut-docs reference n/a (no contract or wire change: same requests, same answers); README n/a; cloud mirror n/a (`sync_admin.go` is not in `cloud-mirror-files.txt`).

## What changed
- **Before:** a replica's pull tick GETs `/api/sync/cloud-links` and then `/api/sync/admin`. When the main didn't answer, the links GET swallowed the transport error, and the admin GET then waited out a second 60 s client timeout before reporting the main as unreachable.
- **After:** `fetchCloudLinks` also returns the transport error (only when `client.Do` failed). `syncPullTick` then reports the main through `primaryContactFailed`, the same call the admin GET's failure made, and ends the tick. Any HTTP answer from the links GET (401/404/500, a bad body, `unchanged`), or a recovered panic, behaves as before: the admin GET still runs.

## Tests (written first, seen red)
- `TestSyncPullTick_LinksTransportErrorSkipsAdminGet_8088`: the main drops the links connection with no answer. Without the fix it failed with "admin GET started after the links GET hit a transport error (a second timeout): [/api/sync/cloud-links /api/sync/admin …]". With the fix it passes: no admin request, "primary unreachable" is logged, and no `sync.pull_version` / `last_contact_at` / `last_pull_ok_at` is written.
- `TestSyncPullTick_LinksHTTPErrorStillPullsAdmin_8088` pins the boundary: a 500 on the links GET still pulls and applies the admin bundle.

## Findings
Reviewer: Fable 5.2, separate agent, read-only. It re-ran the TDD claim itself: red with the pre-fix `sync_admin.go`, green with the fix. It found the early return equivalent to the old admin-GET failure path. `primaryContactFailed` still runs once per tick (PrimaryWatch count, one WARN, rediscovery, relink audit, `Redial`). The deferred `PurgeRelayed` still runs. JoinWatch and the contact keys are untouched. A cancelled context at shutdown behaves as before. `fetchCloudLinks` has no other caller. A handler panic on the main is a 500 through `recoverMiddleware`, not a transport error.

| # | Sev | Finding | Outcome |
|---|---|---|---|
| R1 | low | A failure on the links GET alone (a connection reset once, or headers slower than the client timeout) now ends the whole tick and counts one failure toward "unreachable". Before, the tick still pulled admin, assets, plugins and stock. | Accepted trade-off. The links handler is one small table read, and a DB error answers 500, which still pulls admin. A one-off reset costs one tick (30 s, or the next link nudge). A persistent links-only stall would show up as a main till that is unreachable but online, and would get its own card. |
| R2 | nit | The test asserts the nil-PrimaryWatch log line, not one `ContactFailed` on a real watch | Accepted: both paths share the one `primaryContactFailed` call, which the existing PrimaryWatch tests cover |
| R3 | nit | No test for the recovered-panic path (it resets `transportErr` to nil, so the admin GET still runs) | Accepted: the behaviour is unchanged from before |

## Verification
- gofmt clean, `go build ./...`, `go vet ./internal/pages`, golangci-lint `./internal/pages/...` (0 issues), `guard-data-access.sh` and `guard-fixed-dates.sh` green.
- `go test ./internal/pages/... -count=1` passed (all six packages), including the #7183 cloud-links tests (order, admin rejected, 401/404/500 older main).
- A driven run against two live tills was not done. The change is a background tick with no UI. The test drives `syncPullTick` against a real `httptest` main that drops the connection.

## Verdict
Ship. F5 (bundle size: needs a delta, because a capped bundle would make `Apply` delete links) stays open on ut-docs#8088.
