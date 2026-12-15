# Review: cloud set_setting store.name gets the shop-name check (ut-docs#6747)

Date: 2026-12-09 · Author model: Sonnet 5.5 · Tester: fresh subagent (PASS) · Reviewer: Opus 5.5 (independent, different model from the author)

This completes follow-up **F1** of `2026-11-19-5894-store-name-check.md`: the cloud `set_setting` directive no longer
writes `store.name` unchecked.

## Change

- `internal/config/config.go`: `CheckRemoteStoreName` = `catalogrules.CheckSingleLineName` then `NormalizePlaceName`,
  i.e. `CheckStoreName` without the placeholder refusal (my.'s rename accepts "My Store"; the till must not refuse what
  my. accepted, #5860; a placeholder still shows "Name your shop"). Same error sentinels, never the value.
- `internal/pages/cloudsync_wire.go` `SetSetting` hook: `store.name` (`common.KeyStoreName`) is checked before
  `d.Settings.Set`; a refusal returns `store.name refused: …` (acked `failed`, nothing written, no rederive); the
  trimmed value is what is stored. The F1 park comment is replaced.
- Tests: `TestCheckRemoteStoreName` (config); `TestCloudSetSetting_StoreNameRefused_6747`, `…Normalised_6747`,
  `…PlaceholderApplied_6747` (pages). `TestCloudSetSetting_StoreNameAppliedUnchanged_5894` removed on purpose (it pinned
  the F1 gap).
- `web/help/en/display.md` step 9: my. refuses the same characters and the till re-checks a name when it arrives.

Paired: ut-cloud `fix/6747-store-name-single-line` (deploys first; the cloud refuses the same names at queue time),
ut-docs `reference/manage-shop-catalog-api.md`. No file of `scripts/ci/cloud-mirror-files.txt` changed → no
`cloud-mirror` link needed.

Pre-flight: help topic `updated` (English; translations via the drift warning); docs-shots `n/a (prose only)`;
en.json keys `n/a (none)`; reference `updated` in ut-docs; README `n/a`; ADR `n/a`; review record `this file`.

## Findings

1. **Info (checked, no change)** — boot and LAN paths: only the cloud directive hook changed; every other writer
   already ran `CheckStoreName` (#5894). A till whose stored name already holds a refused character keeps running; it
   reports that name on check-in and the cloud now logs and ignores it (cloud review, caller table).
2. **Info (checked, no change)** — rule parity: cloud `NormalizeStoreName` + single-line and till
   `CheckRemoteStoreName` accept and refuse the same set (both trim first, 80 runes, all Cf but ZWNJ/ZWJ refused, plus
   U+2028/2029 and U+E0100–E01EF); a name my. accepts is never refused here.
3. **Info (accepted)** — the ack failure (AC6) has no dedicated committed test; existing cloudsync tests pin hook error →
   `failed` generically, and the Tester drove the real `cloudsync.Start` loop against a fake cloud (ack `failed`, message
   without the value, name unchanged, control directive applied).

The Tester's other notes were cloud-side and ut-docs wording; fixed there.

## Verification (reviewer)

- TDD re-verified inline: the hook check disabled → `…Refused_6747` and `…Normalised_6747` fail; restored → pass.
- `gofmt -l internal/config internal/pages` empty; `go test -count=1 ./internal/config/...` ok;
  `go test -count=1 -run 'StoreName|CloudSetSetting|5894|6747' ./internal/pages/` ok;
  `golangci-lint run ./internal/config/... ./internal/pages/...` 0 issues.
- Tester: full `go test ./...` exit 0, `golangci-lint run ./...` 0 issues, the ci.yml build-job guards pass (shellcheck
  version guard skipped: tool not installed; no shell changed).

## Verdict

PASS.

## Deferred

- None from this review. Card design follow-ups (placeholder refusal on cloud rename, `NormalizePlaceName` tightening,
  `set_setting` key allow-list) stay with the card's notes.

## PR sweep follow-up (2026-12-09, routine `:41`)

CI `build` failed at `guard-docs-shots_test.sh`: the branch changed `web/help/en/display.md` and `internal/pages/cloudsync_wire.go` without refreshing `web/help/img/manifest.json`. Ran `make docs-shots`: the four `display` screenshots came out byte-identical, and the manifest changed in exactly two hashes (topic `display/en`, surface file `cloudsync_wire.go`). Committed only the manifest. Unrelated PNG drift from the run (alerts, plugins*) was discarded, not committed. `guard-docs-shots.sh` and its `_test.sh` pass locally.
