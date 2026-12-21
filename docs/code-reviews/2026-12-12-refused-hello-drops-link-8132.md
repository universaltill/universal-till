# Review: a refused link hello drops the link at once (ut-docs#8132)

Date: 2026-12-12 · Branch `fix/8132-refused-hello-drops-link` · Lane `lane:cloud-41`
Follow-up of the #7248 review (minor-2, `2026-12-12-link-client-promote-guard-7248.md`).

## What shipped

- `internal/fleetlink/client.go` `runLink`: after `OnHello`, the client re-reads
  its `Target` (the existing `retarget()` closure) before `sendReport(true)`.
  A till promoted between the dial and the main till's hello has no
  `sync.primary_url`, so `Target` reports none. The link closes now
  (`endRetarget`), with no `report` frame sent to the old main till as a
  replica. Before this change, the till sent that report and held the link
  until the next recheck (~30 s).
- The card suggested `LinkClient.Redial()` from `linkOnHello`. That would not
  have worked: the redial signal is read only in the select loop, after the
  synchronous `sendReport(true)`. The check therefore sits in fleetlink,
  where it covers any future `OnHello` that changes the target.
- Tests: `internal/fleetlink/client_refused_hello_test.go` has two tests over
  a fake conn. One is a refused hello: the link ends with `endRetarget`, no
  report is written and the conn is closed. The other is an accepted hello:
  a report is sent and the link stays up (AC2).

## TDD

`TestClient_RefusedHelloDropsLinkWithoutAReport_8132` fails on `origin/main`
with "link still up after a refused hello" and passes with the fix. The
orchestrator verified this, and so did the reviewer in a throwaway worktree.

## Independent review (Sonnet 5.5; the author was Opus 5.5)

Verdict: **approve**, with no blocker or major findings.

- State after `endRetarget` is correct. Deferred cleanup unsets linked and
  pokes `linkChanged`. `Run` then finds no Target, so it calls
  `clearOutage()` and moves to `ModeIdle`. `OnLost` and `markLinkLost` are
  not fired. Accepted.
- Nit: the production `Target` ignores a settings read error (it reads as
  "no main"), so a read failure just after a hello now drops the link. The
  30 s recheck path already does the same, so this is no new class of
  behaviour and costs at most one redial. Accepted, not changed.
- Nit: the AC2 test checks "stays linked" for only 100 ms. That is enough to
  guard against an immediate teardown, which is the regression this change
  could cause. Accepted.
- Nit: no test covers a target *change* at hello time. The path is the one
  the recheck already uses (`TestClient_TargetChangeIsNoticedWithoutARedialCall`).
  Accepted.
- No other caller relies on a report straight after a hello. The periodic
  and on-change reports are unchanged.

## Verification

- `gofmt -l internal/fleetlink` printed nothing. `go vet ./internal/fleetlink/` was clean.
- `go test ./internal/fleetlink/ -race -count=1`: ok.
- `go test ./internal/pages/ ./internal/discovery/ -count=1`: ok.

Pre-flight: help topic n/a (nothing the user sees changes: the link drops
sooner on a promote); reference docs n/a (ADR-0114 already says a target
change redials); en.json n/a; mirrors n/a (fleetlink is not a cloud mirror);
review record updated (this file).

## Deferred

None.
