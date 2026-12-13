# Review: link client writes guarded after a promote (ut-docs#7248)

Branch `fix/7248-link-client-promote-guard`; docs `docs/7248-link-client-promote-guard`
(ut-docs `architecture/lan-sync.md`). Routine `:41` (`lane:cloud-41`).

## Change
- New `linkSetIfReplica` in `internal/pages/sync_link_client.go`: one `SetIfReplica`
  transaction; `ErrNotReplica` logs one INFO line, other errors keep the old WARN.
- `probeMainTill` writes `sync.main_version` through it; when refused it returns
  `(0, nil)` before `applyMainJournalEpoch`, which is already replica-guarded in `internal/data`.
- `markLinkContact` (OnHello, WhileLinked via `refreshLinkContact`) is guarded and never
  calls `MarkMainContact` when refused. The OnHello body moved to `linkOnHello`, which
  returns early on a refused stamp (no pins, pairing-accepted, pull kicks or "linked" log).
- `applyMainHelloPins`: every pin write is guarded; adopting the next pin is one write
  of `{pin: next, next_pin: ""}` instead of two.
- The unconditional `recordMainContact` had no callers left and is deleted.
- AC3 (plugin-records push) was already met on main by #5922 (`recordPushIfReplica`,
  `TestSyncPushPluginRecords_PromotedMidPush..._5922`); nothing changed there.

## Tests
`internal/pages/sync_link_promote_7248_test.go`: 6 tests, with promoted and still-replica
cases for the probe (promote inside the fake main's ping handler), `linkOnHello`,
`applyMainHelloPins` (adopt/hold/drop) and `markLinkContact`. "Absent" is checked as no
settings row (`Get` ok=false). Red first, then green: the Dev note shows the failing assertions.

## Tester (independent, Opus): PASS
12 mutations (each guard reverted alone, early return removed, MarkMainContact before the
refusal, INFO→WARN, adopt without the next-pin clear, …), all killed; the tree restored
byte-identical. gofmt, `go build ./...`, `go vet ./...` and golangci-lint are clean (0 issues).
Full `go test ./...` without -race is green (157 packages). 80 CI build-job guards plus the
private-repo-links guard pass. With -race, internal/data, internal/fleetlink and the
internal/pages subpackages are green, and the link/sync/promote/pin tests in internal/pages
pass in 474 s with no races. The whole internal/pages package under -race hit the
local 40-min timeout in an unrelated test (CI runs it without -race, ci.yml). shellcheck isn't
installed here, and no .sh file is touched.

## Reviewer (independent, Opus; Sonnet built): approve
TDD re-verified in a separate worktree: the probe guard and the contact/adopt guards were
each reverted, and the matching `_7248` tests failed, then passed once restored.
A refused probe returning level 0 is safe: fleetlink clears the outage, waits `RecheckEvery`
in polling mode, then goes idle. It doesn't spin, and nothing outside fleetlink reads the mode.
1. Minor, FIXED: lan-sync.md said "a refused probe does not dial". The probe only writes
   when the main's version changed; normally the refused hello stamp is what stops
   the attempt. Reworded.
2. Minor, DEFERRED → ut-docs#8132: a refused hello leaves the link up for up to 30 s
   and sends one report as a replica. This predates the change, and no data is written.
3. Nit, ACCEPTED: a persistent DB error now logs a WARN per 30 s refresh (it was silent).
4. Nit, FIXED: the probe comment's "poll once" wording.
5. Nit, FIXED: `assertOneLinkSkip`'s failure message.
No file writes or paths in the diff (MkdirAll / cwd-relative checks n/a); no SQL outside
`internal/data`; no user-facing strings.

Pre-flight: walked reviewer/PREFLIGHT.md. Till user-visible behaviour: n/a (internal sync
bookkeeping, nothing on screen). `reference/`/architecture doc: updated (lan-sync.md).
README: n/a. en.json: n/a. Follow-up: #8132 (Backlog). Guards in the gate run clean.
