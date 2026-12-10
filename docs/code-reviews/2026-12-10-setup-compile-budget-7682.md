# Review: setup's 5 s budget covers the first-load WASM compile (ut-docs#7682)

Branch `fix/7682-setup-compile-budget` (universal-till). Built by Sonnet (Dev),
designed by Opus (BA + Architect), tested by a separate Sonnet Tester, and
reviewed independently by Opus (a different model from the author).

## Change
- `internal/plugins/wasm_compile_cache.go`: `compileModule` runs wazero's
  compile on a goroutine when the ctx can end, and stops waiting at
  `ctx.Done`. This is needed because wazero v1.12's serial compile ignores
  ctx. The late module is closed by the goroutine, and `w.abandoned` lets the
  runtime close only after the compile ends. A ctx error never wipes the
  compile cache, never marks it bad and never falls back to a second compile.
- `load`/`compile` take a ctx. `Sync` passes `context.Background()`, so a
  cancelled Sync never marks a plugin broken. `DryAskWasm` passes its caller's
  ctx; `dryAskTimeout` now bounds the ask only, as before in effect.
- `internal/pages/tax_autoinstall.go`: an overrun of the attempt budget is
  logged at Info and returned without `errBasePluginRefused`, so the chip
  stays "installing" and the retry picks it up.
- Test seam `BeforeCompileForTest`, named only in tests (existing guard).

## Tests (fail-before evidence)
- `TestDryAskWasm_ReturnsWhenCompileOutlivesCtx`: fails with compileModule
  forced inline ("still blocked … after its ctx expired").
- `TestSetupGBJoin_BlockedCompileReturnsWithinBudget`: fails with the
  inline mutation (request hangs to the test timeout). Now 5–8 s; also
  asserts spec pending, chip installing with no error class, retry installs.
- `TestDryAskWasm_CompilePanicStillAnswers` (review M1): fails with the new
  deferred answer removed ("never answered after the compile panicked").
- `TestWasmSync_CompileIgnoresSyncCtx`, `TestTaxErrorClass_BudgetOverrunIsNotRefused`,
  `TestSetupGBJoin_ColdCompileWithinBudget`: pins (pass before and after).

## Findings and triage
| id | sev | finding | outcome |
|---|---|---|---|
| M1 | medium | A panic in the compile goroutine was swallowed by `RecoverAndLog` and never answered; on the retry path (app ctx, no timeout) the base-plugin retry loop would wedge until shutdown. | Fixed: a deferred CAS delivers an error unless the outcome was already delivered or abandoned; test added and mutation-proven. |
| L1 | low | An overrun was still wrapped in `errBasePluginRefused` (chip right only because `taxErrorClass` checks ctx first; log read "refused"). | Fixed: returned without the refused wrap only when the attempt's own ctx is done. The first version keyed on `errors.Is(DeadlineExceeded)` and un-refused a guest whose ask hangs past the 2 s ask deadline; CI's `TestTaxFirstLoadCheck_HangingGuestIsRefusedWithinDeadline` caught it (my local run had filtered that test out). |
| L2 | low | Abandoned compiles in tests keep a CPU busy for 15–20 s under -race. | Accepted: bounded, the tests release their hooks; CI timing ran green in Tester's -count=5. |
| L3 | low | The dry-ask test does not directly assert the late module/runtime close. | Accepted: covered by -race on the close/compile overlap and the WaitGroup; no API to observe closing without a new seam. |
| L4 | low | 3 s watchdog tight under -race. | Fixed: 10 s. |
| L5 | low | The post-install `Sync` compile is still inside the setup request, unbounded. | Follow-up card ut-docs#8087 (needs its own design: an aborted Sync load marks a plugin broken). |
| nits | — | comment wording, naming. | Left. |

## Verification
- Tester: both fail-before tests mutation-proven, `git diff` byte-identical after restore; new tests `-race -count=5` green; `go test -timeout 45m ./internal/plugins/... ./internal/pages/...` green; gofmt, vet clean; guards data-access, fixed-dates, core-neutral, kiosk-engine, netaccess, sdk-hostfns, i18n, mail-addresses, notify-producers, pipefail-grep-q, compliance-claims, ci-tests-sandboxed, cloud-mirror-link pass. `guard-deadcode-baseline.sh` could not run locally (tool built with go1.26) — CI checks it.
- After the review fixes: new plugins tests `-race -count=2` green; pages `TestSetupGBJoin|TestTaxErrorClass|TestTaxAutoInstall` `-race` green; golangci-lint 0 issues; `go build ./...` ok.
- Backend only: no UI surface, no strings, no help topic. POST /api/setup is driven through the real mux by the httptest tests.

Pre-flight: help topic n/a (no user-visible change beyond the chip staying "installing", which it already shows); `make docs-shots` n/a; `en.json`/`en.meta.json` n/a; `docs/reference/` n/a (ADR-0172 §3/§4 already state the bound); README n/a; follow-ups → ut-docs#8087.
