# Review: migration tag-compare guard (ut-docs#8162)

Card: ut-docs#8162 (epic ut-docs#8149, ADR-0257 decision 9; enforces the Accepted ADR-0100 against the last release tag). Lane `lane:cloud-41`.

## What shipped
- `scripts/ci/guard-migration-tag-compare.sh`: every `internal/db/migrations/*.sql` in the latest `vX.Y.Z` tag (asked from the remote first; `catimport/*`, pre-release and other tags ignored) must exist in HEAD with the same name and the same `migrationChecksum` (comment-only edits pass, statement edits fail); new files must be numbered above the tag's maximum; no version (10#-normalised) may collide with a differently named file on the live `origin/main` tip. Under `CI=true` an unresolvable tag, an unfetchable `origin/main` or an empty listing fails closed; locally it warns.
- `scripts/ci/migration-checksum/main.go` + `internal/db`'s checksum exported as `db.MigrationChecksum` so the guard never re-implements comment stripping in shell. Used only when file bytes differ.
- `_test.sh` (14 cases, mktemp git repos) and both steps wired into `ci.yml`'s build job after the migration-version-collision guard.
- No merge queue in this repo (`ci.yml` has no `merge_group:`); the PR merge ref plus the live `origin/main` fetch covers the "re-run on the merge-queue commit" part.

## Review (independent, Opus 5.5; code written by Sonnet)
| # | Severity | Finding | Status |
|---|---|---|---|
| 1 | Important | `--depth=1` fetch made a developer's full clone shallow | Fixed: depth only when already shallow |
| 2 | Important | A stale local tag beat the real latest tag (compared v0.40.0, origin had v0.40.1) | Fixed: remote first, local fallback outside CI only |
| 3 | Important | A failed `origin/main` fetch fell back to a stale ref under CI (fail-open) | Fixed + test |
| 4 | Important | Empty tag/main listing (no migrations dir) gave max=0 and passed silently | Fixed + test |
| 5 | Medium | O(n²) subshell collision loop, ~14 s per run | Fixed: lookup table, 1.5 s |
| 6 | Nit | Go helper failure stops the guard without its own ❌ line (still fails) | Accepted |
| 7 | Nit | Absolute `MIGRATIONS_DIR` breaks the helper path (tests only) | Accepted |
| 8 | CI | `desktop-shell` deadcode baseline: the exported thin wrapper `db.MigrationChecksum` was unreachable from every app root (only the CI helper called it) | Fixed: `migrationChecksum` itself is exported as `MigrationChecksum` (boot path calls it), no wrapper, no baseline entry |

## Verification
- Red/green by the reviewer: statement-edit check stubbed, empty-listing check removed, CI fail-closed removed, collision report stubbed: each turned the test red; restored, green. The Dev's red run: 11 failures before the guard existed.
- `guard-migration-tag-compare_test.sh` 14/14; guard on the real tree (also `CI=true`): `matches v0.40.1 and has no number collision on origin/main`; shellcheck clean; `guard-ci-tests-sandboxed.sh`, `guard-data-access.sh` green; `go build ./...`, `go vet`, `go test ./internal/db/ -run 'Checksum|Shipped'`, `golangci-lint` (0 issues), `gofmt -l` empty.

Pre-flight: review record updated; help/manual n/a (CI only, no user-visible change); reference docs n/a (guard is not documented in `docs/reference/`; CLAUDE.md migrations bullet unchanged); en.json n/a; ADR n/a (implements ADR-0100, part of ADR-0257's gate list).

Verdict: ship.
