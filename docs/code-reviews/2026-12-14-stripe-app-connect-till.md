# Review — Stripe App connection on the till (ADR-0260, ut-docs#8204)

- **Branch:** `feat/stripe-app-connect-till` (from `fix/reader-pay-button-label`, PR #3043). No push, no PR yet.
- **Author:** Sonnet 5.5 (Dev). **Reviewer:** pending (a different model, per `reviewer/SKILL.md`).
- **Pre-flight:** web/help `card-readers.md` updated; docs-shots regenerated (276 passed, manifest only, Docs-Shots-Unchanged); `en.json` + `en.meta.json` updated (English only); README n/a (no claim changed); `reference/` n/a; ADR-0260 is Proposed in ut-docs (not edited here); migration 161 pinned in `shipped_migrations_test.go`; release note written by the orchestrator, deferred.

## What shipped
- `internal/paybroker/credential.go`: `credential` op (core only), token in memory, redacted in every formatter, refetch under 2 minutes left or after `invalid_host_credential`, backoff on 429/403/outage, one 5 s bounded call, main/standalone gate.
- `internal/cardreaders/list.go`: `ParseListAnswer` (<= 16 rows, known fields, label 40, only `tmr_` ids).
- Migration `161_card_reader_mode.sql`: `card_readers.mode`.
- `internal/pages/stripe_app.go`: token added (to a copy, at the last moment) to the plugin's list/state/authorize payloads when `payments.stripe.credential_source` is `app`; Find readers, test-shop auto-add, mode-mismatch refusal; decline labels.
- Settings > Payments > Card readers: Find readers, Add, empty state, "Not a reader id".

## Findings
(Reviewer fills in.)

## Reviewer (Fable) and Tester findings, fixed 2026-12-14

Sources: `temp/reviewer-stripeapp-2026-12-14.md` (T1-T7, P1-P2) and `temp/tester-stripeapp-2026-12-14.md`. Fixes by Dev (Sonnet 5.5), tests written first, seen failing. ADR-0260 read from ut-docs (not edited).

| Finding | Fix | Test |
|---|---|---|
| T1 silent fall back to the pasted key | `withHostCredential` returns an error for an app shop with no token; `blockingPaymentEventDispatch` returns a till-made decline (`invalid_host_credential`) and never calls the plugin. Cashier text: "The card connection needs attention. Nothing was charged." Every app payload also carries `host_credential_required: true` so the plugin refuses by itself (plugin P1). Own-key shops unchanged. | `TestTender_AppShop_CloudDown_SaleStillAnswersQuickly` (0 plugin calls, message), `TestTender_OwnKeyShop_UnchangedNoTokenNoMarker`, `TestTender_AppShop_PayloadCarriesRequiredMarker` |
| T2 refunds carried no token | suffix list is now authorize, readers, refund (also the split-tender reversal) | `TestTender_AppShop_ReversalCarriesToken`, `TestWithHostCredential_EveryStripeOpGetsTheTokenOwnKeyNone` |
| T4 dead token reused for up to an hour | `noteHostCredentialDecline(ctx, d, code)` drops the token on `invalid_host_credential`, and on `invalid_secret_key` when the shop uses the app (older plugins); also called from the refund path. New plugin answers `invalid_host_credential` for a 401 on a host token. | `TestTender_AppShop_InvalidSecretKeyAlsoDropsToken`, `TestNoteHostCredentialDecline_OwnKeyKeepsToken`, existing invalid_host_credential test |
| Tester: idempotency test weak | new test calls `addFoundReader` twice directly; without the explicit `GetByRef` guard the second call errors on the unique constraint (verified red by disabling the guard) | `TestAddFoundReader_SecondCallReturnsExistingWithoutError` |
| Tester F3: Find readers with no plugin | new `find_no_plugin` message ("not installed or not ready") | `TestFind_NoPlugin_SaysPluginNotInstalled` |
| Tester: TESTS710 not reaching "Not a reader id" | typed-label check now runs before the plugin lookup, so it is reachable without a plugin | `TestAdd_TypedLabelWithNoPlugin_SaysNotAReaderID` |
| Tester: does core log the payload? | Read: core logs no event payload (bus audit rows hold event type, plugin id, status, handler error text only). Pinned with a test over the log and `audit_log`. | `TestTender_AppShop_TokenNeverInLogsOrAudit` |
| T6 who receives the token | Yes: the bus delivers a `payment.stripe.*` event to every subscriber with an active hook and `events:receive`, so a second plugin could have read it. Fixed in `EventBus.publishWithID`: for `payment.*` events the credential fields go only to the plugin named in `payload.plugin_id`; every other subscriber (and everyone when none is named) gets the payload without them. | `TestEventBus_HostCredentialOnlyForTheNamedPlugin` |

Not fixed here (carded): T3 (nothing writes `payments.stripe.credential_source` yet, feature stays dark), T5 (audit `source=auto`), T7 (typed-id check confirmed only for the Stripe method), additional/replica tills with source `app` still send no marker (they never hold a token; their payments are the main till's concern). `ResetHostCredential` still has no caller on a source change.

Gate (one local run, macOS): every `build` job step replayed from ci.yml; `go test -count=1 ./...` green except two packages that compare a vendored schema with the sibling `../ut-docs` checkout (stale there, not this change) and `internal/plugins`, which passes in a separate run with `-timeout 25m` (default 600s exceeded under load; CI runs it in its own leg). Guard steps that failed only for macOS/BSD tooling (`sed -i`, `date -d`, `sudo`, `RUNNER_TEMP`) or a stale `../ut-docs`: release-orphan-tag-sweep, play-publish, ios screenshot bridge, pipefail-grep test, sdk-hostfns, android guards, windows signing/icon, apt sources, prune-stale-worktrees; and `guard-i18n-meta` flagging `recovery.title` as new against the local `origin/main` (not a key of this change). Playwright default project `card-reader-picker-6566` + `reader-resume-in-flight-7093`: 13 passed. docs-shots: Linux container (amd64, pinned fonts) 276 passed; PNG bytes differ everywhere by 1/255 in one band (same on untouched pages, e.g. about), so the committed PNGs are kept and only `manifest.json` (topic hash for card-readers + three surface hashes) is updated; `guard-docs-shots.sh` passes. Docs-Shots-Unchanged: true.

## Merge with main's #8204 reader list and auto-add (2026-12-14)

Main gained the #8204 reader-list parser and test-shop auto-add (universal-till#3048)
while this branch was in review. Decision (supersession): main's implementation
wins for `internal/cardreaders/list.go` (`Listed`, `ParseListAnswerTrunc`),
`autoadd.go`, `AddDiscovered`, and their tests; none of main's code was changed.

Kept from this branch, adapted on top of main:
- `internal/cardreaders/listinfo.go` (`ListAnswer`, `ListedReader`,
  `ParseListAnswer`, `IsReaderID`): the status, livemode and error-code fields
  the Find readers flow and the "Not a reader id" check need, which main's
  lean parser deliberately drops. Names do not collide with main's.
- migration 161 (`card_readers.mode`, still the next free number, checksum pin
  unchanged) and the `Mode` field in `card_reader_repo.go`, plus its test and
  the test DB helper applying migration 161.
- paybroker credential client, credential gate and token redaction, the
  mode-mismatch refusal (409 reader_mode_mismatch), no silent fallback, cashier
  labels.

Differences to know (ADR-0260: test shop auto-adds only on sandbox, live shops
never auto-add): main's page-open auto-add keys on the shop's test-shop flag
(`isTestShop`) and never calls the provider on a live shop, which matches the
ADR. This branch's explicit Find readers action auto-adds the single online
reader only when the connection AND the reader are in test mode and stores
`mode`; main's `AddDiscovered` stores no mode. So two test-only, idempotent
paths exist (the unique index is the backstop). No ADR conflict. Follow-up: fold
the Find path onto `cardreaders.AutoAdd` once `AddDiscovered` can carry a mode.

Re-verified after the merge: internal/cardreaders, internal/data,
internal/paybroker, internal/db migration tests, internal/pages Stripe and
card-reader tests.
