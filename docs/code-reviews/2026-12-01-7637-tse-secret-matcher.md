# Review: TSE Secret leak matcher no longer trips on a pointer address (ut-docs#7637)

Date: 2026-12-01. Reviewer: Claude Opus 5.5 (the Dev was Sonnet 5.5). Change: test only, `internal/fiscal/tse/tse_test.go` (+35/-1).

Pre-flight: this is a test-only change; no migrations, i18n, UI, help topic or secrets are touched. The PIN `93817264` is an existing test constant.

## What shipped

`TestSecret_UnexportedFieldDoesNotLeak` failed at random on main CI. Its check flagged any string containing a bare `0x39`. A `Secret` printed with `%v` shows its `*secretBox` heap address, and an address such as `0x3981e62b6630` starts with `0x39`.

The fix is a `leaksPIN` helper that matches forms that can only mean the PIN:
- the PIN itself and its hex `3933383137323634`
- `57 51 56`
- `0x39, 0x33` and `0x39,0x33`
- `[]byte{`

A new `TestLeaksPIN_Matcher` pins the pointer false positives and a set of real leak samples.

## Verification (done by me)

- **TDD claim.** With the old check put back into `leaksPIN`, `TestLeaksPIN_Matcher` fails on `"{p:0x3981e62b6630}"` and `"&{0x39}"`. With the new matcher it passes.
- **The test still catches a real leak.** I changed `internal/fiscal/tse/secret.go` so `Secret` holds `secretBox` by value instead of behind a pointer, which leaks the bytes through unexported fields. The test failed on all six struct prints:
  - `%v` / `%+v` gave `{p:{b:[57 51 56 ...]}}` (caught by `57 51 56`)
  - `%#v` gave `tse.secretBox{b:[]uint8{0x39, 0x33, ...}}` (caught by `0x39, 0x33`)

  I restored the file with `git checkout`; its diff is empty.
- **fmt verbs on the raw bytes** (I ran a probe program):

  | Verb | Output | Caught? |
  |---|---|---|
  | `%v`, `%+v`, `%d` | `[57 51 56 ...]` | yes |
  | `%#v` | `[]byte{0x39, 0x33 ...}` (nested: `[]uint8{0x39, 0x33 ...}`) | yes |
  | `%x`, `%X` | `3933383137323634` | yes |
  | `%#x` | `0x3933383137323634` | yes |
  | `%s`, `%q` | contains the PIN | yes |
  | `% x` | `39 33 38 ...` | **no** |
  | `% #x` | `0x39 0x33 ...` | **no** |
  | `%o` | `[71 63 70 ...]` | no |

- **Commands:** `go test -race -count=20 ./internal/fiscal/tse/ -run 'Secret|LeaksPIN'` is ok; the full `./internal/fiscal/tse/` package is ok; `go vet` and `gofmt -l` are clean.

## Findings

1. **nit, accepted, not fixed** (`tse_test.go:322`): `leaksPIN` misses the space-flag hex forms `% x` (`39 33 38`) and `% #x` (`0x39 0x33`). The old bare `0x39` caught `% #x`, so in that narrow form the new matcher is weaker. It does not affect this test: the test only formats with `%v`, `%+v`, `%#v` and `String()`, and all of their leak outputs are caught, as the mutation above shows. A follow-up could add `"39 33 38", "0x39 0x33"` and samples for them; neither can occur in a pointer address. I did not apply it here because the PreToolUse hook (ut-docs#2872) blocks code edits from the Reviewer role.
2. **nit** (`tse_test.go:340`): the sample `main.X{b:[]byte{1}}` looks like what a nested field prints, but `%#v` prints a nested byte slice as `[]uint8{...}`. `[]byte{` matches only a top-level `%#v` of a `[]byte`. The nested case is still caught by `0x39, 0x33`.

**Follow-up (Dev, 2026-12-01): findings 1 and 2 fixed.** `leaksPIN` now also matches `39 33 38` and `0x39 0x33` (samples for `% x` / `% #x` added), and the `[]byte{` sample is commented as top-level only, with a nested `[]uint8{` sample added.

## Verdict

**APPROVED.** The flake fix is correct, the test still catches a real leak through its own verbs, and the race run passed 20/20.
