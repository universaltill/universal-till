# Code review: gen-licenses lists the on-reader Stripe artifact (main CI red since #2852)

Date: 2026-12-09 · Branch: `fix/gen-licenses-appsondevices` · Lane: `lane:cloud-41`
Author: Opus (orchestrator, one-file fix) · Reviewer: Sonnet (independent subagent)

## Context

`main`'s CI `build` job has been red since universal-till#2852 (on-reader app
flavour, ut-docs#7093) merged on 2026-12-08. `go run ./tools/gen-licenses -check`
fails with "declared but not listed: com.stripe:stripeterminal-appsondevices:6.0.0".
`android/app/build.gradle.kts` declares the artifact as `readerImplementation`,
but `tools/gen-licenses/mobile.go` doesn't list it. Every universal-till PR
inherits the red `build`, so this was found while gating ut-docs#7911.

## Change

- `tools/gen-licenses/mobile.go`: `stripeAndroid(artifact, builds)` now takes a
  label for which builds ship the artifact. The labels:
  - core: "Tap to Pay and on-reader builds" (arm64 with `-PtapToPay=true`, and
    `readerImplementation`)
  - taptopay: "Tap to Pay builds only"
  - appsondevices (new entry): "on-reader builds only"
- `web/public/licenses.txt` was regenerated.

## Review findings (Sonnet)

No findings.
- The labels match `android/app/build.gradle.kts:622-634`.
- The licence string is the same as for the other Stripe Android artifacts.
  The reviewer did not check it against upstream; it is consistent with the
  existing entries.
- No other generated copy of the list exists.
- Low: `mobile_test.go` has no assertion for appsondevices. Accepted: CI's
  `-check` against the real `build.gradle.kts` covers drift.

## Verification

`go run ./tools/gen-licenses -check` passes (52 modules). `go test ./tools/gen-licenses` passes. `gofmt -l tools` is empty.

Pre-flight: help topic → n/a; `en.json` keys → n/a; reference/contract → n/a; README → n/a; mirrors → n/a; follow-ups → none.
