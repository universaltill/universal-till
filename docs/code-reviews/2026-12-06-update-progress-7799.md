# Review: till update progress and retry state (ut-docs#7799)

- Branch: `feat/7799-update-progress` (universal-till)
- Card: universaltill/ut-docs#7799 (follow-up of #7793)
- Author: Sonnet 5.5 (Dev). Reviewer: Opus 5.5, an independent subagent and a different model. Tester: Opus 5.5.

## What changed

- `internal/selfupdate/progress.go`: one process-wide progress record (step, bytes done/total, attempt, retrying, error) behind a mutex. Only an apply holding `applyMu` resets it, and writers do nothing outside an apply.
  - Hooks: `withRetry` (attempt, retrying), `downloadVerified` (downloading, verifying, installing) and `downloadTry` (a counting writer that starts at the resumed size, so progress never goes backwards).
- `applyVersion` is split into prechecks + `applyLocked`. The new `PrepareApply(ctx)` takes `applyMu` synchronously, so a busy refusal is still an immediate 409, and returns a `run` func.
- `POST /api/update/apply` keeps every pre-check answer byte-identical. It then runs the apply on the scheduler's server-lifetime context and WaitGroup, not `r.Context()`, and answers 202 `{data:{started,version,message},error:null}`.
- `GET /api/update/status` keeps its three fields and adds `step`, `bytes_done`, `bytes_total`, `attempt`, `retrying` and `error` (translated per request locale; the raw error is only logged).
- Status-bar button (`web/ui/layouts/base.html`):
  - polls every 1 s;
  - while running it is `aria-busy`/`aria-disabled` (not `disabled`, so focus stays on it);
  - a polite `#sb-update-live` region speaks only when the step or try number changes;
  - a reload mid-apply resumes without a POST;
  - a failure goes to `#pos-alert`.
- 8 `status.update_*` keys with metadata, 3 small logical-CSS rules, the help topic `updates.md`, the four golden copies of the script, and the docs-shots manifest (no PNG changed).

## Findings and resolution

| # | Sev | Finding | Resolution |
|---|---|---|---|
| M1 | Medium | `progressEnd` ran as a plain call after `applyLocked`. A panic left the record active mid-step, so every manager page polled forever. | **Fixed:** `progressEnd` is deferred with a panic guard (records failed, then re-panics). New red-first test. |
| T-M10 | Medium (Tester) | Mutating `progressEnd(err)` to `progressEnd(nil)` in `PrepareApply`'s run survived every test. | **Fixed:** new test runs `PrepareApply` + `run()` against a failing release and asserts step failed with an error. Seen red under that mutation. |
| L3 | Low | After an htmx navigation, the restart-wait interval was not stopped, so two loops could run and reload twice. | **Fixed:** the interval is tracked globally and stopped before a new one starts. Golden copies updated. |
| L1 | Low | A nightly apply shows Installing… / Restarting… while it waits for an open sale to close. | Accepted. Tracked as a line on #7799. Manual applies are not affected. |
| L2 | Low | A restart that never happens shows Restarting… for about 3 min on each page load. | Accepted. Tracked as a line on #7799. |
| L4 | Low | The 1 s poll has no in-flight guard. | Accepted. Tracked as a line on #7799. |
| L5 | Low | A 403 while polling counts as a poll error for 15 min. | Accepted. Tracked as a line on #7799. |
| L6 | Low | A 409 busy caused by a nightly update shows "Update not finished". | Accepted. Tracked as a line on #7799. |
| L7 | Low | A test-only hook is assigned without the lock. | Accepted (test-only; passes under -race). |
| T-L | Low (Tester) | `TestDownloadVerified_ReportsBytesAndTotal_7799` hangs until the timeout instead of failing. | Accepted (it still fails the run). |

The reviewer verified: `applyMu` is always released and `run` is called exactly once; the WaitGroup Add cannot follow the shutdown Wait; both endpoints keep the same auth; no raw error reaches the client; server text goes in through `textContent`/`title` only; no double POST and no reload loop; the i18n keys and metadata are present; the CSS is logical.

## Tester

- **Mutations:** 10 of 11 failed a test. The one survivor (M10) is closed by the new test above.
- **Driven run:** a real till build against a fake release server, with Playwright stubbing apply and status.
  - Every step was checked: checking, 0/40/100 %, retrying try 2 and 3, MB with no total, verifying, installing, restarting, failed.
  - Checked at 360x740, 1024x600 and 1280x800, light and dark, plus RTL. UX §7 passed.
  - The live region changed only on a step or try change; a reload resumed without a POST; the failure reached `#pos-alert`.
- **Not driven:** a real signed release download, de/fa strings, kiosk hardware.

Pre-flight: gofmt -l . (empty), go build ./..., go vet on internal/selfupdate and internal/pages, golangci-lint on both (0 issues), guard-i18n, guard-i18n-meta, guard-rtl-logical-css, guard-no-showmodal, guard-no-native-confirm, guard-help-topics, guard-fixed-dates and run-docs-shots-guard green; go test ./internal/selfupdate/... -race; the full go test ./internal/pages (669 s) at the Dev step; and the Update/Golden/Salon/Demotion/Status subsets after the fix round.
