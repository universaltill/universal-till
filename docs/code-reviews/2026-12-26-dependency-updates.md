# Dependency updates and Android download retries (2026-12-26)

Branch `chore/deps-1226`, from `main` `fd6c159ae`, later brought up to
`095c117ba` (v0.46.1). Independent review: approved. The branch also carries the
armv7 smoke fix, see `2026-12-26-armv7-seccomp-flake.md`.

## Dependency updates

| What | From | To |
|---|---|---|
| Go (`go.mod`, read by every workflow and the release build; `Dockerfile`) | 1.27.1 | 1.27.5 |
| `golang.org/x/net` | 0.57.0 | 0.65.0 |
| `golang.org/x/image` | 0.44.0 | 0.45.0 |
| `github.com/xuri/excelize/v2` | 2.11.0 | 2.11.1 |
| `golang.org/x/{crypto,mod,sync,sys,text,tools}` | | what the others need |

Not moved: `modernc.org/sqlite`, the pinned `modernc.org/libc` fork, wazero,
`golang.org/x/mobile`. The nested modules (`catimport`, `reportspec`,
`sdk/plugin`) keep their own `go.mod`: the till builds with the versions of its
main module, and a change there would need a new tag.

Notes read for a change of behaviour:

- Go 1.27.2 to 1.27.5: fixes only. Among the bug fixes are a wrong 32-bit ARM
  result, a Windows stack fault around registry calls and quadratic stack
  scanning with many goroutines on one lock. All matter on till hardware.
- excelize 2.11.1: fixes only. Stored numbers follow Excel's precision.
  The release has no change to how a normal product file is read.
- `x/net`: the till calls `html`, `idna` and `publicsuffix` only; its own tests of
  these pass unchanged.

## Android download retries

Release run 51870514947 failed because Maven Central answered 429 in the middle
of the signed APK build; the clean-up then removed the draft and the release
started again.

- `scripts/ci/gradle-net-retry.sh` repeats a Gradle command, with a doubling
  pause, only when a repository did not answer (429, 5xx, timeout, broken
  connection, DNS). A compile error, a failed test, a 404, a 403 or a signing
  error ends at once with Gradle's own exit code. One exception: Gradle prints
  no cause for a failed plugin lookup, so that is repeated too, also when the
  version is simply wrong.
- The Gradle task `resolveBuildDependencies` downloads the libraries of every
  variant and builds nothing. `release.yml`, `android-ci.yml` and
  `play-publish.yml` run it in a step of its own. In `release.yml` it runs
  before the signing key is decoded. The Android plugin fetches one tool
  (`aapt2`) only while it builds, so the builds run through the script as well.
- No Gradle cache in the jobs that lead to a signed app. A pull request cannot
  write a cache that `main` reads, but any workflow on `main` can, and the
  build does not check a cached library (there is no Gradle dependency
  verification file). A wrong library in a signed app is worse than a retry.
- `play-publish.yml` builds a released tag; a tag older than the script skips
  the step.

## Checks (Mac, Go 1.27.5)

- `govulncheck ./...` with these versions: no findings in the code the till calls.
- `go build`, `go vet`, cross builds for Linux (amd64, arm64, armv7), Windows (amd64) and macOS, the macOS
  desktop shell, licence page, `libc` fork guard, lint, `sdk/plugin`: passed.
  `catimport` and `reportspec` tests pass with the new versions.
- Full `go test ./...`: still running when the PR was opened; CI runs it whole.
  Seen so far: two `*VendoredSchemaIsCurrent` tests fail on this Mac, and fail
  the same on `main` (they compare with a local docs checkout that is behind).
  One timing test (`..._FastWithRandomCloudIDsAndUnlinkedMarks`) took 183 ms
  against a limit of 100 ms on the loaded Mac; run alone it passed twice.
- Contract tests: the first CI run failed. `pact-go` links with `-L/tmp`, and Go
  1.27.5 checks every library file in such a folder, so it stopped at its own
  half-written files in `/tmp`. The step now sets `GOTMPDIR` to the runner's
  temp folder. In a Linux container (arm64) the tests fail the same way without
  it and pass with it, also with an empty build cache. The till is not affected.
- `resolveBuildDependencies` with real repositories: 65 classpaths, 76 files.
- Gradle against a local server with real answers: a library download was
  repeated on 429 and 503 and not on 404. For a plugin lookup Gradle prints the
  same text for all three, so all three are repeated.
- `gradle-net-retry_test.sh` (fake `gradlew`) was red before the wiring and
  before the plugin case, and passes now.
- Benchmark against `fd6c159ae` on this Mac (before `x/image` and the merge):
  start-up level. CPU time per operation, lowest / median: repeated scan
  -11 % / -3 %, first scan 0 % / -3 %, sale with the mirror on +6 % / -2 %. The
  typed scan and two other kinds of sale ran only in a first, noisy round. Not
  measured on a Raspberry Pi.
