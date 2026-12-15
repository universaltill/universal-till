# Code review — store Download / install refuse before any cloud call on a till with no store identity (ut-docs#8012)

Branch `fix/8012-download-no-store-identity`. Code: Sonnet Dev. Review:
independent Opus reviewer (round 1). Tester: separate Sonnet agent. Round-2
fixes re-verified by the orchestrator (revert → red, restore → green).

## What shipped

- `internal/enroll/enroll.go`: `HasStoreIdentity()` — an env-pinned or
  persisted store id; never config's store-NAME fallback (`UT_STORE_NAME` /
  "My Store") that `config.Load` puts in `Marketplace.StoreID`.
- `internal/pages/plugin_api.go` `lazyRegisterRefusalKey`: after the
  operator-fixable guards (#7657), any other ADR-0200 guard (dev build, demo,
  never-register, country, replica, setup unfinished) on a till with no store
  identity answers **409 `plugins.install.error.not_registered`**
  (non-retryable; install saves `Retryable: false`). Store Download and
  install-from-marketplace now stop before `checkinAfterRegistration`,
  `EnsureSigningKey`, `POST /v1/downloads/tokens` — no identity-less request
  leaves the till. Registered tills are unchanged (`CredentialsComplete` early
  return, or `HasStoreIdentity`).
- New key `plugins.install.error.not_registered` (English + `en.meta.json`,
  ADR-0160), mapped in the store detail page's JS error map;
  `web/help/img/manifest.json` surface hash refreshed (no rendered pixel
  changed → `Docs-Shots-Unchanged: true`).
- Tests: `internal/pages/lazy_register_refusal_8012_test.go` (download +
  install refusals seeded with `config.DefaultStoreName`, zero hits on a
  counting fake cloud; registered till still reaches the cloud),
  `TestHasStoreIdentity_8012`. Test harness `pinStoreIdentity` gives tests
  that model a registered till a real enroll identity (setup only; no
  assertion changed in the 15 touched existing tests).

## Findings

| # | Sev | Finding | Outcome |
|---|---|---|---|
| R1 | must-fix | Reviewer: the first take checked `TrimSpace(eff.Marketplace.StoreID)==""`, but `config.Load` defaults it to the store name, so on a real till the branch never fired (scratch test: hits=1, 502 `download_failed`). Tester found the same independently. | **Fixed**: `enroll.HasStoreIdentity()`. Re-verified: with the field check restored both 8012 refusal tests FAIL; with the fix they PASS. |
| R2 | should-fix | Tests modelled an empty StoreID that production never has. | **Fixed**: seeded `config.DefaultStoreName`. |
| R3 | should-fix | `configuration` ("Marketplace installation is not configured.") misleads a replica / dev / setup-unfinished till. | **Fixed**: new `not_registered` key. |
| R4 | nit | Doc comment's first sentence stale. | **Fixed**. |
| T1 | info | Tester: registered-till 8012 test exits through `CredentialsComplete`, so it is weak as an over-fire guard; the modified store tests fail under an always-firing guard, which covers it. | Accepted. |
| R5 | info | Only two callers (install :383, download :596); cloud directive / setup base-plugin paths don't call the helper. Replica vouched through its main never persisted a store id and already got a cloud 502 — now a clear refusal instead. e2e seam waives dev/never-register, so seamed e2e tills are unaffected. | No change. |

## Verification

- `go build ./...`, `go vet ./internal/pages/ ./internal/enroll/`, `gofmt -l internal/`: clean.
- `go test ./internal/pages/ -run '8012|7657|Store|Install|Download|Enrol|Terms|Takeaway|AppStore|HandleInstall'`: ok (161 s); `go test ./internal/enroll/`: ok.
- guard-i18n, guard-i18n-meta, guard-docs-shots, guard-data-access, guard-fixed-dates: pass.
- Tester (round 1 code): false-pass revert and over-fire checks as above; `internal/plugins` hit the 600 s default timeout in untouched WasmRuntime idle-sweep tests (environment slowness, untouched package) — CI runs it.
- No driven run: one new string in an existing error slot, no layout change.

Pre-flight: help topic n/a (existing error slot, no flow change); `en.meta.json` updated; reference/ n/a; README n/a; review record this file.

Verdict: approve after R1–R4 fixes.
