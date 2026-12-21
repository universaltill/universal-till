# Code review: the signing outage record opens by itself, with its cause and length (ut-docs#8211 slice 1a, 2026-12-14)

Branch `feat/8211-signing-outage-record`, commit b3860891 plus the review fixes below. Part of ut-docs#8211 (slice 1a of ADR-0241 Amendment 2026-12-14). The code was written by Sonnet 5.5. The independent review was Opus 5.5 (a different model from the author). Tester and UX ran as separate subagents.

Pre-flight: review record (this file) updated. `web/help/en/hardware-tse.md` updated (prose only; the unsigned-sales page has no docs-shot, so `make docs-shots` n/a). New `en.json` keys: English plus `en.meta.json` only (ADR-0160). `reference/` n/a: ADR-0241 Amendment 2026-12-14 already describes the record. Migration n/a: the `fiscal_signing_outages` table already exists. README n/a. Mirrors n/a: no file in `scripts/ci/cloud-mirror-files.txt` changed. Follow-ups: export fields (slice 1b), the DSFinV-K writer (ut-plugin-tax-de) and cloud sync of the record stay on ut-docs#8211.

## What shipped

- **Open on the first unsigned sale.** `declareUnsignedFiscalSale` opens an outage at that sale's `failed_at`, after the journal marker is written. It uses the existing `OpenSigningOutage`, which inserts only while no outage is open, so later unsigned sales join the open one. A cannot-sign refusal opens nothing. The write is best-effort: an error is logged and never touches the sale or its journal marker.
- **Cause.** Each skip return of `dispatchFiscalSignAsk` now carries a stable, country-neutral cause: `offline`, `breaker` or `switch`. A failed ask maps to `signer_unreachable` (backend) or `signer_error` (entry).
- **Close on a real approved signature.** After an `approved` ask, `closeSigningOutageOnApproval` reads whether an outage is open and, if one is, closes it through the existing `recordSigningOutageClose`. That function still keeps the outage open while the owner's switch is off. The existing closes are unchanged: the breaker probe, the switch back on, and boot.
- **Documented behaviour change.** The first cause stays. When the breaker trips after a run of failures, the outage the first failure opened (`signer_unreachable`) stays the one record. It is not replaced by `breaker`. `TestOutageLog_BreakerOpensAndTheProbeCloses` was updated to match.
- **Page.** The outage log gets a Duration column (h/min, "Under a minute", or a dash while ongoing) and a label for every cause. An unknown or legacy code shows "Other cause", never the raw code.
- **SQL.** The new query, `HasOpenSigningOutage`, lives in `internal/data`. `guard-data-access.sh` passes.

## Verification

- **TDD, re-verified by the reviewer** in a throwaway worktree, without touching the real tree:
  - Behavioural revert: the open call in the declare path and the close-on-approval call removed, symbols kept. Six tests fail: `OpensOutageAtFailedAt`, `ApprovedSignatureClosesOutage`, `BreakerTripKeepsOneOutageFromFirstFailure`, both `OutageCause_*`, and the updated `BreakerOpensAndTheProbeCloses`.
  - Reverting only the switch/breaker tagging fails `TestOutageCause_SwitchOffSkipRecordsSwitch`. The offline test still passes because `offline` is the fallback, which is the intended behaviour.
  - Reverting only the template fails `TestUnsignedPage_OutageDurationAndReasonLabels`.
  - The data-layer tests for `HasOpenSigningOutage` and `DurationSeconds` fail to compile without the change. `ConcurrentOpensWriteOneRow` and `IdempotentKeepsFirstReasonAndStart` describe the existing insert and pass on main by design.
- **Commands.** `go test -count=1 -run 'Outage|Signing|Unsigned|FiscalSign' ./internal/pages/ ./internal/data/`: ok. `gofmt -l`: empty. `golangci-lint run ./internal/pages/... ./internal/data/...`: 0 issues. These guards pass: `guard-i18n.sh`, `guard-i18n-meta.sh`, `guard-help-topics.sh`, `guard-compliance-claims.sh`, `guard-rtl-logical-css.sh`, `guard-data-access.sh`, `guard-fixed-dates.sh` and `guard-core-neutral.sh`.
- **Tester evidence.**
  - Full `./internal/pages/` and `./internal/data/` pass.
  - The mutation run found no surviving mutant in the new logic.
  - Driven run of the built till with five seeded outages. `/ui/fiscal/unsigned-sales` rendered every cause label and duration, and the raw legacy code was not shown (screenshot at 1024x900).
  - Not done: a real unsigned sale through the running app, because it needs a signed `fiscal.sign.ask` plugin. The httptest tenders run through the real mux instead.
- **UX evidence.**
  - The table fits, the empty and ongoing states read correctly, and the Duration cell has `white-space:nowrap`.
  - Note: the existing `reason_breaker` label is close to the new `reason_signer_unreachable` label (finding 3).
  - The UX agent also flagged `placeholders` removed from unrelated meta keys. Not in this branch: the commit's `en.meta.json` diff only adds lines.

## Findings (independent review, Opus 5.5)

1. **Low, FIXED.** `closeSigningOutageOnApproval` used the tender's request context. If the client hangs up after the signer approved, the sale is still recorded (detached, ADR-0044 D1), but the open check failed with `context canceled` and the outage stayed open until the next approved sale. The check now runs on `context.WithoutCancel(ctx)`. The new test `TestCloseOnApproval_IgnoresACancelledRequest` fails without the fix and passes with it.
2. **Low, ACCEPTED.** There is a race between two tills or terminals:
   - Sale A's ask fails at t0.
   - Sale B is approved at t1 and closes the open outage (there is none yet).
   - Sale A's declaration then opens an outage at t2.
   That record stays "Ongoing" until the next approved sale, the breaker probe or a restart. It never touches a sale or the journal, and the next approved signature corrects it. Opening at the moment of failure would only narrow the window. Kept as is.
3. **Nit, FIXED (help).** The help prose said the breaker cause is "failed several times in a row", while the page label reads "The signer did not answer". The help now uses the label's words ("the signer did not answer several times in a row"). Renaming the existing key's English text is left to the owner: it would make Weblate translations stale, and the label now appears rarely, because the first cause stays.
4. **Info.** The close-on-approval check adds one indexed `EXISTS` read on a small table to every approved sale. It writes only while an outage is open. Errors are logged and never fail the sale. Accepted.

Other checks:
- Money and fiscal journal: the `unsigned_fiscal_signing` marker and its payload are unchanged, and no sale is edited or re-signed (ADR-0056).
- The outage's `started_at` equals the marker's `failed_at` (both truncated to the second), so the outage's own sale is always inside its count window.
- No compliance claim (ADR-0040). The help says the record stays on this till and nothing is sent.

## Verdict

**Approve with fixes applied.** Changed in review: `internal/pages/fiscal_unsigned_sales.go`, `internal/pages/fiscal_signing_outage_auto_test.go`, `web/help/en/hardware-tse.md`.

## Deferred

Tracked on ut-docs#8211:
- Export fields for the outage (slice 1b).
- The DSFinV-K writer in ut-plugin-tax-de.
- Cloud sync of the outage record.
