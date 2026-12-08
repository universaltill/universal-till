# Review: plugin download says which step failed (ut-docs#7996, slice 1)

- Date: 2026-12-08
- Branch: `fix/7996-artifact-download-errors`
- Card: ut-docs#7996 (slice 1 of a hard card; the card stays open)
- Author: Dev subagent (Sonnet). Reviewer: independent subagent (Opus), different model.
- Lane: `lane:cloud-41`

## What changed

A plugin download that failed at the artifact GET showed "The download didn't
finish. Press Download again" for every cloud answer, and retried even when
retrying could never help. The cloud's error code was never read. This is the
text in the owner's screenshot on the card.

- `internal/plugins/marketplace/client.go`: `ReadErrorCode` reads the cloud
  error envelope's `code`: at most 4 KiB, codes matching `^[a-z0-9_]{1,64}$`
  only, never the message or body.
- `internal/plugins/download_manager.go`: a non-2xx artifact answer is a typed
  `ArtifactHTTPError{Status, Code}` whose text carries no URL, token or body.
  Only 5xx, 429 and 408 are retried; every 4xx stops after one request. Every
  `*url.Error` from the HTTP client is unwrapped, so the token-bearing URL no
  longer reaches error text, logs or the install-intent report. The final error
  counts real attempts ("after N attempt(s)").
- `internal/plugins/install_status.go`: `bundle_unavailable` (404) and
  `bundle_invalid` (422) are permanent, from the token request and the artifact
  GET; a token-path `bundle_invalid` about the device architecture maps to the
  existing `incompatible` message. `artifact_unavailable`, 5xx, 429 and 408 map
  to the new retryable `download_unavailable`; anything else stays
  `download_failed`.
- `installer_marketplace.go`: the ack reason stays `download_failed` for the
  typed error (ut-cloud's ack metric does not know new reasons; follow-up below).
- Three English keys (`plugins.install.error.bundle_unavailable`,
  `bundle_invalid`, `download_unavailable`) with `en.meta.json` metadata, the
  inline `T` map in `web/ui/pages/plugins_store_detail.html` (else the raw key
  would show), and three rows in `web/help/en/plugins.md`.

## Review findings (round 1, Opus)

| # | Sev | Finding | Outcome |
|---|---|---|---|
| M1 | Medium | ut-cloud also answers 422 `bundle_invalid` for an architecture mismatch on the token path, so an arm64 till would be told the file is damaged | Fixed: architecture/incompatible message → `plugins.install.error.incompatible`; both cases in `TestClassifyInstallError_ArtifactAnswers`. Orchestrator mutation-checked it (removing the branch fails the test). |
| L1 | Low | "download failed after 6 retries" after a single permanent answer | Fixed: counts attempts; `TestDownloadFailureTextCountsAttempts`. |
| L2 | Low | 408 retried but classified as `download_failed` | Fixed: `download_unavailable`; `TestDownload408IsRetried`. |
| L3 | Low | resume test did not prove a Range request was sent | Fixed: asserts `Range: bytes=4-`. |
| L4 | Low | no test pinned 416 → restart from scratch | Fixed: `TestDownloadResume416RestartsFromScratch`. |
| L5 | Low | error-body read bounded only by the 30-min client timeout | Accepted: 4 KiB cap; follow-up note on the card. |
| L6 | Info | cloud's catch-all artifact answer is 403 `invalid_token`, now a one-try stop | Accepted; ut-cloud follow-up on the card (send 5xx for transient errors, distinct `incompatible_arch` code, ack reasons). |
| L7 | Low, pre-existing | `plugin_api.go` update response carries raw install error text | Out of scope; noted on the card. |

Second review round not needed: round 1 found no high-risk issue; fixes re-verified by targeted tests.

## Testing

- Tester (separate agent): 10/10 mutations caught; `go test -timeout 25m ./internal/plugins/... ./internal/pages/...` pass; gofmt, vet, golangci-lint 0 issues; i18n, i18n-meta, help-topics, compliance, competitor, help-breadcrumbs, help-terms, rtl, mail, data-access, core-neutral, no-native-confirm, no-showmodal, private-repo-links guards pass.
- Driven run: real till built from the tree against a local fake cloud; 404 `bundle_unavailable` → the page shows the English sentence after one artifact request (~0.4 s), button re-enabled; 503 `artifact_unavailable` → `download_unavailable` sentence; 360 px width wraps with no horizontal scroll; till log has no token and no artifact path.
- After the fix round: targeted `go test -run 'Download|Classify|MarketplaceCode|IsRetryable|AckFailure|ReadErrorCode' ./internal/plugins/...` and `-run TestStoreDownload_ ./internal/pages/` pass.

Pre-flight: help topic → updated (`web/help/en/plugins.md`, `make docs-shots` re-run); `en.json` keys → updated with `en.meta.json`; reference/contract → n/a (no wire change, the cloud codes already exist); README → n/a; mirrors → n/a (no file on `cloud-mirror-files.txt`); follow-ups → ut-docs#7996 stays open (setup defaults with background retry, own-host catalogue, LAN/file install, live root cause from the reporter's till log, ut-cloud codes/ack reasons).
