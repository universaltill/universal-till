# Review: a manager-approved held-order cancel claims only the order it approved (ut-docs#8099)

- **Date:** 2026-12-11
- **Card:** universaltill/ut-docs#8099 (split from #7142; gap accepted in #7096)
- **Branch:** `fix/8099-held-cancel-claim-unchanged` (PR universaltill/universal-till#2998); docs: ut-docs#8114 (ADR-0093 Amendment B note)
- **Roles:** BA, Architect (Opus brief), UX, Dev (Sonnet) in the first cycle; after its budget stop, the step-0c sweep (#5153) ran Tester (separate agent) and an independent Opus 5.5 review. The orchestrator applied the review fixes.
- **Pre-flight:** help topic `web/help/en/open-orders.md` updated; new key `open_orders.cancel.error.changed` in `en.json` + `en.meta.json` (English only, ADR-0160); ADR-0093 note in ut-docs#8114 (no new ADR, so no index change); `reference/` n/a (no reference page describes the claim wire format beyond ADR-0093); README n/a; cloud mirror n/a (no file in `cloud-mirror-files.txt`); docs-shots n/a (existing banner/toast, no layout change); kiosk n/a (cashier `Engine` only).

## What shipped
- `POST /api/sync/held-sales/claim` takes optional `expected_updated_at` + `expected_payload_sha256`. The main till claims only while both still match: `ClaimAndTombstoneIfUnchanged` guards the DELETE in-statement on `updated_at`, and a payload-hash mismatch rolls the same transaction back. Otherwise it answers `changed: true` and takes nothing. A hash without a timestamp, or a hash that is not 64-char lowercase hex, gets 400.
- Only the manager-PIN-approved cashier cancel sends the expectation, built from the same bound read the approval was checked against. Resume and the manager's own cancel send byte-identical bodies to before (`changed` is `omitempty`).
- New outcome `cancelChanged`: no delete, no table release, no audit row, no fiscal dispatch, and never a fallback to the local copy (on the main till's own path too). The page shows a banner; the popup shows a toast and sends `HX-Trigger: held-changed`.
- An older main till ignores the fields. The replica re-checks the claimed row and hands it back on a mismatch.
- A `primary_synced` mirror is refused before the PIN prompt when the main till didn't answer (L1 of the #2990 review).

## Findings (Opus 5.5 review: approve-with-fixes, no High/Medium)
| id | severity | finding | outcome |
|---|---|---|---|
| L1 | low (security) | `ClaimAndTombstoneIfUnchanged` with a blank `expectedUpdatedAt` silently dropped the hash and claimed unconditionally, so a row with a blank `updated_at` lost the #8099 guard on the main till's own path | **fixed**: hash-only guard; test `TestClaimIfUnchanged_HashOnlyStillGuards` (red without the fix, checked) |
| L2 | low | the endpoint accepts `expected_updated_at` without a hash (weak at 1 s resolution) | accepted: no caller sends it; the only caller always sends both |
| L3 | low | mixed versions only: an old main till claims a changed row, and the give-back is stamped with the primary's now(), so a re-park in that gap could be overwritten | accepted: same risk as the existing resume give-back, and only while a pre-#8099 main till is in the shop |
| L4 | low | replica local-only fallback: `repo.Delete` after `expect.matches` is unconditional | accepted: the main till doesn't know that id, so no other till can edit it |
| L5 | nit | dead `bound` lines in `UnchangedRetryCancels`; wrong bearer constant in `UnreachableMainTill_LocalOnlyStillPrompts` | **fixed** |
| — | nit | `heldSaleBoundRead` reads `replicaSyncTarget` twice | accepted (one settings read) |

## Tester (separate agent)
- Data and pages held/claim/cancel subsets pass, with and without `-race`. Full `internal/data` and full `internal/pages` pass without `-race`; CI runs pages under `-race` (it takes more than 40 min in this container).
- Mutations, each reverted:
  - (a) dropping the `r` rebind: killed 5/5 by the popup hot-path test (703–712 ms vs 700). This is not flaky: the stub always sleeps 700 ms, and the correct path takes about 300 ms.
  - (b) ignoring the hash: killed.
  - (c1, c2) falling back to the local copy: killed.
  - (d, d2) skipping the re-check, or the give-back: killed.
  - (f) dropping the pre-PIN mirror refusal: killed.
  - (e) dropping the local-only `expect.matches` check survived. The Tester added `TestHeldCancel8099_Replica_LocalOnlyEditedBeforeClaimRefused`; I re-checked it myself: it fails with the check deleted and passes with it restored.
- UI: `GET /open-orders?tab=hold&err=open_orders.cancel.error.changed` through the real handler renders the banner text (97 chars, max 100). No browser screenshots were taken (existing banner/toast styles). Playwright e2e runs in CI.
- gofmt, vet, golangci-lint (0 issues), and the i18n, i18n-meta, fixed-dates, help-topics, data-access, no-native-confirm and rtl guards are clean.

## Verdict
Approve after L1/L5. Merge ut-docs#8114 first.

## CI follow-up
`guard-deadcode-baseline.sh` (desktop-shell job) flagged `claimHeldSaleOnPrimary` as unreachable: once every production caller used `claimHeldSaleOnPrimaryIf`, only tests called the wrapper. The wrapper is removed, its contract comment moved onto `claimHeldSaleOnPrimaryIf`, and the tests now call it with a `nil` expectation (the same request body as before).
