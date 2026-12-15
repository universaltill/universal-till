# Review: fiscal cloud-account credential, status ask and Connect screen (ut-docs#7296, epic #7812)

Germany is shadow/test only (ADR-0040); no compliance claim anywhere. Spec: ADR-0226 amendment 2026-12-03 (H1-H3), merged in ut-docs#7820.

Author: Sonnet 5.5 (dev). Reviewer: Opus 5.5, fresh context, two rounds (round 1 full, round 2 scoped to the fixes). Tester: Sonnet 5.5, full local gate once plus a post-fix pass.

## What shipped
- `internal/fiscal/cloud_account_credential.go`: separate-file store for the till-entered account id and token (main till only, never synced, never in cloud).
- Host function `fiscal_credential_get` + permission `fiscal:credential`, gated: permission, active `fiscal.sign.ask` owner, main till, provider match; `-1/-2/-3/-4` per reference.
- `internal/netreach/diagnose.go`, `internal/pages/fiscal_provider_status.go`: `fiscal.provider.status.ask` (test, recover), granted hosts only, TLS never skipped; the event joins the exclusive fiscal group.
- Connect screen (`fiscal_provider_connect.go`, template), help topic `cloud-signing-connect`, English-only keys and meta, SDK binding, docs-shots regenerated.

## Findings and outcome
| ID | Finding | Outcome |
|---|---|---|
| H1 | ut-cloud `hostabi` and `permlint` mirrors lack `fiscal_credential_get` / `fiscal:credential` | fixed in a companion ut-cloud PR merged straight after this one (mirror test passes against this branch) |
| M1 | Test/Recover ask used the sale-reserved WASM slot; concurrent presses | fixed: excluded like `tips.suggest.*`; one test/recover at a time (busy 409) |
| M2 | POST rendered in place (reload re-posts, could re-send a recovery receipt) | fixed: POST-redirect-GET to the fixed connect path; results stored and shown on reload |
| M3 | Satellite view and help text told the user to do the impossible | fixed: read-only banner only; help text corrected |
| M4 | docs-shot of the new topic is a "Not found" page (same as `hardware-tse.png`) | deferred: needs a DE + flag docs-shots till and a stub signer; card named in the batch report |
| L1 | Last-test time not localised | fixed (`httpx.FormatDateTime`) |
| L2 | No size cap on the signer's answer | fixed (4 KiB, over-cap = `parse`) |
| L3 | Diagnosis tried only the first resolved address | fixed (all addresses) |
| - | Recovery outcome not audited; duplicate writer; unused key; over-long token message; stale comments/baseline | fixed |

Round 2 (scoped, Opus): approved; four fixes reverted in a throwaway copy, each test failed as expected. Round-2 Lows handled by the orchestrator: L7 (diagnosis now under a 10 s context while the one-at-a-time lock is held) fixed; L8 (window between the failed-mode check and write for two overlapping recovery presses) fixed with a recover-handler mutex held across check, ask and write. Honest note: the new L8 test passes with or without that mutex, because the status ask's own lock already refuses the second concurrent press; the mutex closes the millisecond window a deterministic test cannot hit. N7/N8 accepted as nits.

## Verification
Tester (full local gate once, plus a post-fix pass): build, vet, gofmt, golangci-lint 0 issues; `go test -race` 134 packages (five heavy packages hit the 30 min timeout under load and pass without `-race`); `internal/pages` and `internal/plugins` pass; guards 81/87, the rest not this change (pre-existing `guard-never-register` fails on untouched files; qemu/argument-needing scripts not runnable locally). Pre-existing failures proven on clean origin/main: a data race in `TestMainReceiptsSource_TimesOutAndDoesNotCacheFailures`, a timing test in `internal/data` under `-race`. docs-shots regenerated in the `ds-gen` image, `guard-docs-shots` passes. Connect screen driven over real HTTP in Chromium at 360 px and 1024x600, en/de/ar (RTL): PRG, busy 409, satellite view, token never in HTML, URL, audit or logs. Not verified: Pi on-screen keyboard, dark theme, a real signer plugin (WP3), Playwright e2e suite, longest-translation overflow (de/ar strings are English until Weblate).

Pre-flight: help topic `updated` (`cloud-signing-connect`, pointer in `hardware-tse`); docs-shots `updated`; en.json + en.meta.json `updated` (English only); `reference/` pages `updated` in ut-docs#7820; README `n/a` (nothing stale); both mirrors (till + ut-cloud) `updated` (companion PR); DE docs-shot capture `deferred -> card`.

Verdict: approved. Ships dark: the Connect link and Test button stay hidden until a signer declares the status hook and `fiscal:credential` (WP3).
