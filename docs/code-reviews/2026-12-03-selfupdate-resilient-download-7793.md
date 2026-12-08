# 2026-12-03 — self-update: resumable, retrying download; plugin checker fetches a cold catalog; step-named failure banner (ut-docs#7793)

Pre-flight: till user-visible behaviour: `web/help/en/updates.md` updated (new section "If the download is slow or stops"); docs-shots: no screenshotted pixel changed, surface hash refreshed in `web/help/img/manifest.json` (e8853618, `guard-docs-shots.sh` passes); `reference/` page: n/a (no ut-docs reference documents the update transport timeouts or the retry behaviour; grep of `ut-docs/reference` for update download timeouts finds none); `en.json`: 6 keys added, `status.update_failed` removed, all 6 described in `web/i18n-meta/en.meta.json`, baseline line removed (English only, no translation edited); README: n/a (no claim changed); ADR: n/a (ADR-0178 integrity root unchanged, no new decision); migration: none; signing/manifest mirrors: n/a (no manifest, host function or contract field touched); review record: here; follow-ups: D1–D4 below.

## What shipped

Branch `fix/7793-selfupdate-resilient-download` (universal-till PR #2881), 4 commits, 32 files.

- **A. Plugin update checker.** `UpdateChecker.FetchingWhenCold()` reads the catalog through `CatalogRepository.GetOrFetch` (cold: one synchronous fetch capped by the catalog timeout; stale: cache + background refresh). Used by the scheduler tick and `POST` manager check (`handleCheckUpdates`); `RefreshPendingUpdates` (inline in `ReloadPlugins`) stays cache-only.
- **B. Resilient transport** (`internal/selfupdate/fetch.go`). Cloned default transport with 30 s dial/TLS, 60 s response-header, `DisableCompression`, no whole-request timeout; per-try stall timer (60 s without body bytes); `withRetry` with 5 s→60 s backoff, 10-minute no-progress window, 12 idle / 40 total tries; HTTP `Range` resume of the artifact within one apply (200 = restart from 0, bad Content-Range / 416 = delete and restart at once, 206 to a non-Range request = protocol error); a checksum mismatch on a resumed file deletes it and downloads once more from 0, a second mismatch (or a mismatch without resume) is a `StepVerify` error. The SHA-256 lookup now runs before the download, so a missing checksums entry fails with no transfer. Release JSON, `checksums.txt` and `.sig` go through `fetchSmall` with the same retries. Archive, Windows installer and macOS `.dmg` paths all use `downloadVerified`.
- **C. Messages.** `StepError{Step, Tries, Transient}` tags each step (text unchanged, so `followErrorCode` is unaffected); the apply handler answers a transient give-up with a step-named, plural-aware message plus a retry sentence that names the nightly window only when `autoUpdateTick` would really run (main/standalone, schedule on, not a dev build), else "tap the update button". Status-bar label "Update not finished — tap to retry"; the failure banner is sticky (`pa.dataset.sticky = '1'`) so the 5 s status poll no longer hides it.
- **D. Help.** `web/help/en/updates.md` section on slow/stopped downloads.

## Review (Opus 5.5, independent)

Verdict: **APPROVE WITH FIXES** — R1 must be fixed before merge; the rest are accepted or deferred.

**Final: APPROVED.** R1 fixed on the branch (see "R1 fix" below); R2–R6 accepted or deferred.

| # | Severity | Finding | Outcome |
|---|---|---|---|
| R1 | Medium | `fetch.go:155-157` / `:382`: `isTransient` treats every non-HTTP error as transient, including a **local write** failure inside `io.Copy(f, …)` in `downloadTry`. A till whose disk/SD card is full gets `write …: no space left on device` (confirmed with a throwaway probe: `downloadTry` to `/dev/full` → `transient=true`, `n=0`), so it retries 12 idle tries over ~8 min of backoff, then shows "Couldn't download the update after 12 tries — the connection is too slow or blocked, or the download server isn't answering". Before this PR the same failure gave the generic "could not be installed" message with no retry. The card's point is a *truthful* message; this one sends the operator to check the network when the disk is full. | **Must fix.** Wrap the file side of the copy (e.g. a small `writerErr` wrapper around `f`, or check `errors.Is(err, syscall.ENOSPC)`/`*fs.PathError` from the write) as a non-transient error (or `errProtocol`-like `errLocalWrite`) so it fails at once with the generic key; add a test with a writer that fails (or `/dev/full` on linux, skipped elsewhere). |
| R2 | Low | The manual `POST /api/update/apply` still runs `Apply(r.Context())` synchronously. With retries it can now take many minutes (up to ~10 min per step without progress, longer while making progress). If the operator leaves the page (a full navigation, closing the window) the request context is cancelled and the attempt — including a half-finished resume — is abandoned silently. The help's "the till keeps trying by itself … Selling is not affected" is true for the nightly path, and for a manual press only while that page stays open. Pre-existing shape, made more visible by the longer duration. | **Deferred → D1** (run the manual apply detached from the request, `context.WithoutCancel` + status via `/api/update/status`). Optional same-branch wording tweak in help step 1: "keep this screen open while it does". |
| R3 | Low | `base.html:1638`: the sticky flag reuses ut-docs#5298's "outcome unknown" semantics, so while the update-failure banner is visible a later *generic network* alert from `showAlert('network')` (app.js:2079, 3323) is suppressed. A live "can't reach the till" message is hidden behind a stale update message until the banner is dismissed. Server errors and explicit messages still replace it; the connection chip in the status bar still shows offline. | Accepted for this card (the UX gate chose sticky deliberately and the alternative — the 5 s poll hiding it — made the banner invisible). **D2**: a distinct `data-sticky="update"` that network alerts may replace. |
| R4 | Nit | Pressing "Update not finished — tap to retry" leaves the previous sticky failure banner up during the new attempt; if the retry answers `already_current` the old failure stays until dismissed. | **D2** (hide the update banner when a new attempt starts). |
| R5 | Nit | A try that delivered the whole file but errored at the very end (stall after the last byte) resumes with `Range: bytes=N-`, gets 416, and the file is deleted and fetched again from 0. Correct, only wasteful. | Accepted (rare; could treat `416` with `Content-Range: bytes */N` where N == have as complete). |
| R6 | Info | `ResponseHeaderTimeout` removal is caught only by a hang (Tester's mutation d), not a fast assertion; `TestUpdateTransportTimeouts` pins the configured value, which is enough. | Accepted. |

Checked and found correct:

- **Integrity (ADR-0006/ADR-0178).** Every artifact path (archive, Windows installer, mac `.dmg`) reaches install only after `downloadVerified` returned nil, i.e. after `verifySHA256` of the *finished* file against the signed `checksums.txt`. A resumed file that mismatches is deleted and re-downloaded once, then verified again; a second mismatch is `StepVerify` (never retried). The expected hash is looked up before any byte is fetched. Authenticode / codesign checks still run after the checksum. `ErrSignature`, `ErrUntrustedAsset`, `ErrDemoDenied`, size cap and protocol errors are non-transient; 4xx other than 408/429 are non-transient; 5xx/408/429 and transport/stall errors transient.
- **Range resume.** 200 to a Range request truncates (`os.Create`) and restarts; 206 with a missing or wrong start deletes the file and restarts at once (skip-wait); 416 deletes and restarts; 206 to a non-Range request is refused. `resumed` is only set by a try that wrote bytes, so a fresh full body after an earlier resume is not misread as resumed. `DisableCompression` keeps offsets equal to file offsets. Range survives the GitHub → CDN redirect (test). Temp dirs are fresh `MkdirTemp` per apply and removed on every error path (`defer RemoveAll`, `discard`, `cleanupOnErr`); no stale-file append across applies.
- **Timers/goroutines.** `stallBody` is closed on every path (deferred `Close` stops the timer and cancels the try context); the `Do` error path cancels; `sleepCtx` stops its timer; parent cancellation during a try or a backoff ends `withRetry` without a transient flag (generic message, no false "retry" text).
- **Retry hint.** `updateApplyRetryHint` mirrors `autoUpdateTick`'s gates (replica → follow path, schedule enabled incl. the unset-means-on default, dev build) and the till's own jitter; the other nightly skips (unsupported install, busy basket) cannot co-occur with a transient download give-up from a manual press, or only defer within the window. No false nightly promise found.
- **Redirects / hosts.** Unchanged from main: no `CheckRedirect` before or after; the asset host check (`selfupdate.go:306`) still runs before download and the checksum is the trust root.
- **CLAUDE.md.** No SQL outside `internal/data`/`internal/db`; no hardcoded user-facing strings (base.html uses `{{ T }}`); en.json + en.meta.json only, no translation edited; no modal / `showModal` / native confirm; no physical CSS; no compliance or competitor wording; no cwd-relative path (all paths from `MkdirTemp`/`os.Executable`); no file write into a directory that might not exist; plugin signature verification untouched. Checkout never touches the update path; the cold catalog fetch runs only in the scheduler goroutine and the explicit manager check.

## TDD re-verification (reviewer, personal, in the review worktree; tree clean after each)

1. Deleted `pa.dataset.sticky = '1';` from `web/ui/layouts/base.html` → `TestBaseLayout_UpdateFailureBannerIsSticky_7793` FAIL: "update failure banner is not sticky: the 5 s status poll hides #pos-alert (app.js htmx:afterRequest)". Restored → ok.
2. Replaced `hdr["Range"] = …` in `fetch.go` with a discard → `TestDownloadVerified_DroppedConnectionResumesWithRange` FAIL: `second request Range = "", want "bytes=10000-"`. Restored → ok.
3. Reverted the scheduler to `NewUpdateChecker(...)` without `.FetchingWhenCold()` → `TestPluginUpdateCheckTick_ColdCacheFetches_7793` FAIL: "pending count = 0, want 1 after the cold fetch". Restored → ok (and `TestReloadPlugins_ColdCacheDoesNotWaitOnFetch_7793` ok).

`git status` clean after all three.

## Verification (reviewer, personal)

- `go build ./...` ok; `go vet ./...` ok; `gofmt -l .` clean; `GOOS=windows` and `GOOS=darwin go vet ./internal/selfupdate/` ok (mac test compile-checked only, not run).
- `go test ./internal/selfupdate/ ./internal/httpx/ -race` ok (12.4 s / 13.0 s).
- `go test ./internal/pages/ -run 'Update|7793|Golden|ByteIdentical'` ok (includes `TestItemsRail_SwitchOffIsByteIdenticalToMain` and `TestServiceTemplateReplaysSalonByteIdentical`, the Tester's earlier golden failures — now fixed).
- `go test ./internal/plugins/ -run 'CheckForUpdates|UpdateChecker|FetchingWhenCold'` ok.
- Guards: i18n, i18n-meta, no-showmodal, no-native-confirm, rtl-logical-css, help-topics, docs-shots, fixed-dates, data-access, compliance-claims, netaccess, mail-addresses, core-neutral — all pass.
- Disk-full probe for R1 (throwaway test file, deleted): `downloadTry` → `/dev/full` returns `write /dev/full: no space left on device`, `isTransient` = true.
- Not run here: full `go test ./...`, golangci-lint, the whole `ci.yml` guard sweep (Tester ran them on the same code before the last two docs/sticky commits; Tester reported `guard-catimport-version` / `guard-shellcheck-version` as environment-only failures).

## Deferred (cards to file)

- D1 Manual "Update now" runs detached from the HTTP request so leaving the page doesn't abandon a long retry/resume (R2).
- D2 Update-failure banner: its own sticky kind that a live network alert may replace, and hidden when a new attempt starts (R3, R4).
- D3 Treat 416 with `bytes */N`, N == bytes held, as a complete download (R5).
- D4 Optional `reference/packaging.md` line on the update transport (Dev deviation 8).

## R1 fix (Dev, Sonnet) and re-verification (orchestrator)

- `internal/selfupdate/fetch.go`: `downloadTry` copies through a `localWriter` wrapper around the file; its write errors become `*localWriteError` (same text and chain) matching the new `errLocalWrite` sentinel, which `isTransient` returns false for. Body-read errors (connection reset, stall timer) never pass through the wrapper and stay transient.
- Test `TestDownloadVerified_LocalWriteFailureNotRetried` (`/dev/full`, linux only): one request, `Transient=false`, `Tries=1`, text contains "no space left on device". `update_api_i18n_test.go` gains a row pinning that a non-transient download error maps to the generic `settings.update.error.failed`.
- Re-verified personally: with `errLocalWrite` removed from `isTransient` the test fails (`transient=true tries=3, want a non-transient single try (err write /dev/full: no space left on device)`); restored, `go test ./internal/selfupdate/ -race` ok, `go test ./internal/pages/ -run 'UpdateApplyErrorKey|7793'` ok, gofmt clean.

## Tester (Sonnet, separate agent)

Mutations of the Range skip-wait, `TLSHandshakeTimeout`, the Range header and the sticky line are all caught. Driven: real `selfupdate.Apply` against a local TLS release server — mid-body drop at 88 bytes resumed with `Range: bytes=88-`, checksum verified, binary swapped; 503 throughout gave up after 3 tries with the download-step error; handler answered 502 with the step-named text (Apply→handler link reconstructed via the `updateApplyFn` seam, restart stubbed; the running till binary and macOS were not driven). Found two defects in the sticky fix (golden byte-identity tests and the docs-shots surface hash), both fixed in 9e6b38ad / e8853618. Full gate otherwise green (`go test ./internal/plugins/` ok in 1027 s; `catimport` tag and shellcheck-version guards fail only for lack of tags/binary in the container).

