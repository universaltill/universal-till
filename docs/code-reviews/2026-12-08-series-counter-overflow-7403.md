# Number series: a corrupt counter never wraps to 1 (ut-docs#7403)

Found by the round-2 review of ut-docs#6924 (finding L5), and present on
`main` before that. In `internal/data` `nextInSeries`, a stored counter of
`MaxInt64` overflowed on `+1`, and the result was clamped to `next = 1`.
The till could then issue receipt (or invoice) numbers that already exist.

## Change
- `internal/data/number_series_repo.go` `nextInSeries`:
  - A stored counter outside `[0, MaxInt64-1]` cannot take `+1`. This is
    `restorenum.ParseCounter`'s domain. Such a counter is treated as
    corrupt and re-seeded from what was really issued (`seed()`), the
    same path a series with no row takes.
    - Receipts: `maxReceiptSeq`, bounded to `RestoreNumberMax`.
    - Invoices: `maxInvoiceSeq`.
  - The restore floor still applies after the re-seed.
  - The old `next < 1 → 1` clamp is gone. A negative value is raised to 0
    before `+1`. If the counter is still at the int64 ceiling after the
    re-seed, the call is refused with an error, and nothing is stored.
- Tests (`number_series_test.go`):
  - `TestNextReceiptNo_CorruptCounterNeverReissues`: `MaxInt64` with
    receipts 1–3 issued → 4, then 5.
  - `TestNextReceiptNo_CounterBelowCeilingCountsThenReseeds`:
    `MaxInt64-1` issues `MaxInt64`, with no wrap and no repeat. The next
    call re-seeds to 4, never 1.
  - `TestNextReceiptNo_CounterAboveRestoreMaxContinues`:
    `RestoreNumberMax+1` → `+2` (review M1).
  - `TestNextInSeries_RefusesAtInt64Ceiling`: a seed at `MaxInt64` is
    refused and no row is stored.

## Review (independent, Sonnet; author Opus)
Round 1:
- **Medium M1: fixed.** The first take re-seeded anything above
  `restorenum.Max` (10^15). A restore floor near the bound legitimately
  counts past it (Max+1, Max+2, …). The bounded receipt seed would then
  re-issue Max+1. The insert would fail on the UNIQUE constraint, and the
  reseed-retry would loop, blocking sales. The corrupt test is now "cannot
  take +1", and a regression test pins Max+1 → Max+2.
- **Low L2: accepted.** The ceiling refusal can only trigger for invoices.
  Receipt seeds are bounded and floors are parsed with `ParseFloor`, so a
  sale is never refused. An invoice series whose stored row is corrupt at
  `MaxInt64` fails closed with a wrapped error rather than wrapping. This
  is the intended behaviour for a fiscal number.
- **Nit: partly taken.** The Max+1 and MaxInt64-1 paths now have tests.
  Prefixed series use the same code path, and their seed is already
  covered by the #6663 tests.

Round 2 (the fix only): **approve**, no new findings.
- Nit, accepted: after `MaxInt64-1` issues `MaxInt64`, a later re-seed
  ignores that number, because the seed scan is bounded to Max. The counter
  can never issue it again.

## Verification
- TDD: the new tests failed on `main`'s code. The MaxInt64 case re-issued
  `000000001`, and the ceiling test got 1 instead of an error. Mutation,
  inline: with the re-seed condition reverted to `!ok`, the CorruptCounter
  and BelowCeiling tests fail. With the fix restored, they pass.
- `go test ./internal/data ./internal/db` (full, -count=1): ok. That
  includes the #6293, #6906 and #6924 restore tests. `-race` on the
  number-series, receipt, invoice and restore tests: ok. A full-package
  `-race` run hit the default 10-minute timeout here, in unrelated settings
  and backup tests, while two race runs competed on 4 CPUs. CI runs the full
  race gate.
- gofmt, vet, build, golangci-lint on `internal/data` (0 issues), the data-access and fixed-dates guards, and every
  `ci.yml` build-job guard runnable here pass. armv7-seccomp needs
  qemu-user, shellcheck-version needs shellcheck and cloud-mirror-link
  needs PR context, so those three run in CI. `deadcode` fails to parse the container's
  stdlib (`math/rand/v2`, a toolchain mismatch), so it runs in CI.

Pre-flight: help n/a (no user-facing change); docs-shots n/a (no UI);
en.json/meta n/a (no strings); reference/README n/a (counter internals are
not documented outside the code).
