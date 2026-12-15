# Review — plugin artifacts come only from the marketplace origin (ut-docs#7798)

- **Date:** 2026-12-06
- **Branches:** universal-till `feat/7798-plugin-artifact-origin`; ut-cloud `test/7798-download-url-relative` (test only)
- **Card:** universaltill/ut-docs#7798
- **BA / Architect:** orchestrator notes (audit + acceptance criteria AC1–AC5)
- **Built by:** Sonnet (Dev)
- **Reviewed + tested by:** Opus 5.5. Tester and Reviewer ran as **one Opus agent** because the card was near its time budget. The reviewer model differs from the author's.

Pre-flight: `web/help/` n/a (no shop-owner-visible change: a refused URL surfaces through the existing generic install-failure message key via `ClassifyInstallError`); docs-shots n/a (no template, CSS or JS touched); `en.json` / `en.meta.json` n/a (no new strings; the new errors are internal, logged only); reference docs updated (`docs/marketplace-config.md` "Plugin downloads"); README n/a (does not describe the download path); till↔cloud mirrors n/a (no manifest field, contract or mirrored constant changed; `bundle_url` was already relative in the consumer contract test); ADR n/a (tightens the ADR-0006 trust chain, no new decision); follow-ups: none filed (see Deferred).

## What shipped

**Audit result: no GitHub host on the plugin runtime path.** ut-cloud issues a relative `bundle_url` (`/api/v1/downloads/artifact/<token>?release_id=<uuid>`, `downloadsvc/service.go` `generateDownloadURL`) and `handlers/downloads.go` `artifact` streams the bytes from our blob store itself (200 or 206, no redirect to a blob or SAS URL). Listing `icon_url` is never written by cloud code. GitHub remains only in the till's own self-update (`internal/releasesource`, `internal/updates`), out of scope (#7793/#7799). So nothing needed moving; the change pins the property.

universal-till:
- `marketplace.Client.ResolveURL` resolves a relative bundle URL as before, returns a same-origin absolute URL unchanged, and refuses any other origin (scheme, host, effective port) with `ErrForeignBundleOrigin`. With a dev override active the configured real `EndpointURL` origin is also accepted (requests fall back to it). Both callers (`installer_marketplace.go`, `installer_store.go`) are covered; the error names the host only, never the path or token.
- `DownloadManager` sets `CheckRedirect = refuseForeignRedirect`: keeps Go's 10-hop cap, follows same-origin redirects, refuses a redirect to another origin with `errForeignRedirect`, which `isRetryable` treats as permanent.
- Tests: `TestResolveURL` (same-origin absolute incl. explicit default port / upper-case host), `TestResolveURL_RefusesForeignOrigin` (github.com, objects.githubusercontent.com, third CDN, scheme change, port change, scheme-relative `//github.com`), `TestResolveURL_DevOverrideAcceptsBothOrigins`, `TestDownloadRefusesCrossOriginRedirect`, `TestDownloadFollowsSameOriginRedirect`.
- `docs/marketplace-config.md`: "Plugin downloads" section.

ut-cloud:
- `internal/api/downloadsvc/download_url_relative_7798_test.go`: the issued `DownloadURL` has no scheme/host and starts with `/api/v1/downloads/artifact/` (no existing test pinned this; `handlers/downloads_test.go` and `public_surface_7742_test.go` only route the path).

## Caller hunt (is any legitimate absolute foreign URL refused?)

- `ResolveURL` and `NewDownloadManager` have exactly two non-test callers, the marketplace and store installers. Replica plugin sync (`cloudsync_wire.go` → `installer.Install`) goes through the same cloud endpoint; `internal/pages/sync_plugins_test.go` serves `bundle_url` from the endpoint server itself and passes.
- `scripts/mock-marketplace` serves catalogue `artifact_url`s on `127.0.0.1:8082` but implements no download-token endpoint, so its URLs never reach `ResolveURL`; `update_checker.go` `ArtifactURL` is display data, never fetched. No e2e fake cloud (`e2e/*.mjs`) emits a `bundle_url`.
- Mobile (`mobile/mobile.go`) only defaults `UT_MARKETPLACE_ENDPOINT_URL` to `https://cloud.universaltill.com/api`; same installers.
- Other plugin-runtime HTTP (`wasm_hostfns.go`, `wasm_httpstream.go`, `revocation.go`, `telemetry_client.go`, `install_reporter.go`) is not an artifact fetch and does not use `DownloadManager`.
- ut-cloud's artifact endpoint never redirects, so refusing cross-origin redirects breaks nothing.

## Findings

| # | Sev | Finding | Outcome |
|---|---|---|---|
| 1 | Medium | A refused redirect's error carried the **full redirect target**: net/http wraps the `CheckRedirect` error in a `*url.Error` whose text is `Get "<target URL with path and query>"`. That string is logged and sent to the marketplace intent (`reporter.Report(..., err.Error())`), so a foreign signed URL's signature (e.g. a SAS `sig=`) would travel verbatim. | **Fixed.** `downloadOnce` unwraps the `*url.Error` for `errForeignRedirect`, so the error names the host only. The test now redirects to `...?sig=secret-sas-value` and fails if the path or query appears in the error (verified red without the unwrap). |
| 2 | Low | `errForeignRedirect` being non-retryable was untested: the redirect test passed even if every retry re-contacted the origin. | **Fixed.** The test counts origin hits and requires exactly 1 (verified red, "origin requested 4 times", without the `isRetryable` line). |
| 3 | Low | An `http://` endpoint behind an ingress that 301s to `https://` on the same host would now be refused (scheme differs). | **Accepted.** Every shipped config (`packaging/pos.env.example`, `mobile.go`, `pos.env.dev`) uses `https://`; an http endpoint would already break the catalogue's POST calls on such a redirect. Allowing a same-host https upgrade is a possible later relaxation if a real site needs it. |
| 4 | Nit | `Download`'s final error says "download failed after N retries" even when it stopped after one non-retryable attempt. | **Accepted, pre-existing** (same for checksum mismatch). |
| 5 | Nit | Dev-override mode: a token issued by the real endpoint after a fallback is still resolved against the dev override endpoint when relative. | **Accepted, pre-existing and dev-only**; unchanged by this card. |

Recurring-bug check: no new file write (the part-file / promote paths are unchanged and already `MkdirAll` their directories); no new path, so no cwd-relative path where `paths.Data` belongs. Token check: `ErrForeignBundleOrigin` and `errForeignRedirect` messages carry `Host` only; `ackFailureReason` still maps the error to a coarse code (`download_failed`).

## Verification

- **TDD re-verified** in a throwaway worktree of the WIP commit: reverted `client.go` and `download_manager.go` to `origin/main`, keeping only the two sentinel declarations so the tests compile (a build failure is not a red). `TestResolveURL_RefusesForeignOrigin` failed (`ResolveURL("https://github.com/...") = "https://github.com/...", <nil>; want ErrForeignBundleOrigin`), `TestResolveURL_DevOverrideAcceptsBothOrigins` failed (`foreign origin with dev override: <nil>`), `TestDownloadRefusesCrossOriginRedirect` failed (`err = <nil>, want errForeignRedirect`; the foreign "evil" bytes were downloaded). Restored HEAD: all pass. Worktree removed with `git worktree remove --force`. The review-fix assertions (findings 1, 2) were checked red/green the same way.
- universal-till: `go build ./...`, `go vet ./internal/plugins/...`, `gofmt -l` clean, `golangci-lint run ./internal/plugins/...` 0 issues; `go test ./internal/plugins/marketplace/... ./internal/pages/...` ok (pages 565 s); `go test ./internal/plugins -run 'Download|Install|Marketplace|Store|Sync' -count=1` ok (re-run after the fixes); `guard-i18n.sh`, `guard-data-access.sh`, `guard-fixed-dates.sh`, `guard-private-repo-links.mjs` pass.
- Full `go test ./internal/plugins` not run locally: it exceeds go test's default 10 m here (Dev saw it in `TestWasmRuntimeSyncLifecycle` on clean main too). Pre-existing and environmental: CI runs that package in its own `test-heavy (internal/plugins)` leg with a 20 m timeout, and that leg is green on `main` (check-runs for `main`, 2026-12-06).
- ut-cloud: `go test ./internal/api/downloadsvc/... -count=1` ok; `gofmt -l` clean. The test fails if `generateDownloadURL` ever returns a scheme or host.
- **Tester:** no UI surface touched (no template, CSS, JS or string), so no screenshot or driven run; nothing visible looked at. Runtime behaviour is covered by httptest servers through the real `DownloadManager` HTTP client and redirect handling.

## Verdict

Approve, with the two review fixes above (redirect-target leak in the error, non-retry assertion).

## Deferred

- None filed. Finding 3 (same-host http→https upgrade) is a relaxation to consider only if a real deployment needs an http endpoint.
