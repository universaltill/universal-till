# Review: fiscal signing circuit breaker + owner on/off switch (2026-12-11)

Branch `feat/fiscal-sign-circuit-breaker`. Owner order 2026-12-10: circuit
breaker, manual on/off switch and automatic off/on for the cloud signer.
Combined Tester + Reviewer (Opus 5.5), one change.

## What shipped

- `internal/pages/fiscal_sign_breaker.go` (new): one breaker per till
  (`*common.Deps`). 3 failed asks in a row (`fiscalSignFailedBackend` /
  `fiscalSignFailedEntry`) open it; an approval resets the count. While it
  is open, or while `fiscal.signing_switch == "off"`, `dispatchFiscalSignAsk`
  returns `fiscalSignSkippedOffline` with its own reason and does not ask the
  signer. A background goroutine probes every 30 s with
  `askFiscalProviderStatus(.., "test")` and closes the breaker when the
  probe passes.
- `internal/pages/fiscal_signing_switch.go` (new):
  `POST /api/settings/fiscal-provider/signing`. Same gates as the provider
  change (flag, market, main till, owner role, owner PIN). Switching on also
  closes the breaker. The switch is audited.
- A Signing card on `web/ui/pages/fiscal_provider.html`, 11 `en.json` keys
  with metadata, a help section in `web/help/en/cloud-signing-connect.md`,
  and an updated docs-shots manifest.
- Late signing is untouched. A skip is recorded as `outcome: "offline"` and
  `known_offline: true`, so `ListFiscalSignReconcileCandidates` (which
  selects only `backend` and `known_offline = 0`) never picks it up. Nothing
  asks again later, as ADR-0056 requires.

## Findings

| # | Sev | Where | Finding | Status |
|---|---|---|---|---|
| 1 | **high** | `fiscal_sign_breaker.go:44-47, 140-160`; `fiscal_sign_hook.go:818-823, 856` | The breaker covers **every** `fiscal.sign.ask` signer on **every** till, but only one kind of signer can close it again: a fiskaltrust record behind the status ask. Other signers fail the probe every time. The tax-de plugin on its fiskaly path answers `no_credential` (`ut-plugin-tax-de/src/fiscaltrust.go:251`), a signer with no status-ask hook gets `Available=false`, and so does an uninstalled or replaced signer. In all these cases 3 failures in a row pause signing until the process restarts. On a till with `DE_TSE_PROVIDER_CHOICE_ENABLED` off (today's production) the provider page returns 404, so no screen shows the pause and nothing can switch signing back on. This breaks the "flag off = today's behaviour byte for byte" rule and the help text's "resumes by itself". Fix: run `noteFiscalSignResult` and the breaker part of `fiscalSigningSkip` only when `fiscalRecoverReachable(ctx, d)` holds (flag + market + fiskaltrust active + main till + status signer), and stop the probe loop when that turns false. | open: Dev |
| 2 | medium | `fiscal_sign_breaker.go:131-135` | The owner switch is read on every sale whatever the flag, market or provider. If the owner switches signing off and then the flag goes off or the provider changes to `none`, the Signing card disappears (`ne .current "none"`, or a 404) but sales stay unsigned, and no screen shows it or can undo it. Use the same gate as finding 1, or clear the switch when the provider changes. | open: Dev |
| 3 | medium | `fiscal_sign_breaker.go:44-47` with `fiscal_provider_status.go:141, 189` | During an outage the probe holds `fiscalStatusBusy` for up to 5 s, plus up to 10 s of step diagnosis on `transport`, every 30 s. For up to about half the time, the owner's Test and Recover buttons get `Busy`. That is exactly when the owner needs them. Each probe also runs `recordFiscalStatus`, so the screen's "last test" result is rewritten every 30 s by a test the owner never pressed. Fix: give the probe its own ask path that skips `recordFiscalStatus` and the diagnosis, and that steps aside (counts as "not yet") when the lock is taken. A `Busy` answer already counts as "not yet", so the loop does not get stuck. | open: Dev |
| 4 | medium | `fiscal_sign_breaker_test.go:31-32, 89-104` | Under `-race` two tests fail. (a) A data race: the test cleanup writes `fiscalBreakerProbeEvery` while a probe goroutine started by an earlier test reads it (`fiscal_sign_breaker.go:119`). (b) `TestFiscalBreaker_ProbeClosesItWhenTheSignerAnswersAgain` is flaky: the 20 ms probe is set before the tenders, so on a slow run it closes the breaker before line 103 checks that it is open. The test passes 8 of 8 times without `-race`, and CI does not run `-race` on `internal/pages`, so this is a flake risk, not a red CI. Fix: give the probe interval and probe func to the breaker (or read them once under the lock), make the probe goroutine stoppable (`t.Cleanup` / a done channel), and set the 20 ms interval only after the breaker is open. | open: Dev |
| 5 | low | `fiscal_sign_breaker.go:114-131` | A narrow window (check, then act) can leave an open breaker with no probe. The goroutine sees "closed", but before its deferred `probing=false` runs, the breaker opens again. `startProbe` sees `probing==true` and returns, the old goroutine then exits, and the breaker stays open with no probe running. Decide whether to exit and clear `probing` under the same lock hold. | open: Dev |
| 6 | low | `fiscal_sign_breaker.go:153` | `fiscalSignFailedEntry` (the backend answered, but unusably, for one sale) counts towards a "backend down" breaker. Three odd baskets in a row pause every sale until the next probe passes. This is acceptable once finding 1 is fixed (the probe then closes it within 30 s), but it is better to count only `FailedBackend`. | accepted / Dev's choice |
| 7 | low | `pos_api.go:1153-1157`, receipt key `receipt.fiscal.not_signed_notice` | A sale skipped because the owner switched signing off prints "Signing (TSE) not reachable or failed" and raises the staff "report the outage, then recover" flag. That is accurate for a breaker skip, but loose for a deliberate switch-off. The journal reason does tell the two apart. In Germany a deliberate switch-off is still a TSE outage to report, so the wording and the flag can stay. | accepted |
| 8 | low | `fiscal_sign_breaker.go:54-66` | A successful manual Test from the owner does not close the breaker, so the card still says "Paused" until the next probe or a switch-on. This is minor UX. | deferred |

Checked and OK:
- Breaker state is always under `b.mu`, the `probing` flag stops a second
  probe from starting, and in production `fiscalBreakerProbeEvery` /
  `fiscalBreakerProbe` are never written.
- The zero-plugin fast path is untouched: the new code runs after
  `HasSubscribers`, and `TestFiscalSignAsk_ZeroPluginTillAllocatesNothing`
  passes.
- Checkout is never blocked: a skip returns at once and the sale completes.
- Refunds take the same skip and declare path (`refund_page.go:1420/1500`),
  which is consistent.
- The switch POST: owner PIN, PIN removed from the form, refused (409) on a
  satellite, audited, `sdSet` with its existing reviewed exception.
- The breaker is per till, not per signer. That is right, because the
  `fiscal.sign.ask` exclusive group allows one active signer, provided
  finding 1 limits it to the signer that can be probed.
- Template uses `T` keys only and no left/right CSS. All keys are in
  `en.json` and `en.meta.json`, English only. The help topic was updated in
  the same branch. Compliance wording is clean: nothing claims a
  certification.
- The two recurring bugs: no file writes and no paths in this change, so
  neither applies.

## Verification

- `go vet ./internal/pages/`: clean. `gofmt -l internal/pages/`: clean.
- `go test -race ./internal/pages -run 'TestFiscalBreaker|TestFiscalSigningSwitch|TestFiscalProviderPage_ShowsTheSigning|TestFiscalSignAsk' -count=1`:
  **FAIL**, with the 2 failures in finding 4. All other tests in that set pass.
- `go test ./internal/pages -run TestFiscalBreaker_ProbeCloses -count=8` (no race): ok.
- Guards: i18n, i18n-meta, compliance-claims, help-topics,
  rtl-logical-css, core-neutral and fixed-dates all pass.
- Not run (by order): the full `go test ./...`, which the orchestrator runs
  as the batch gate, and e2e. The rendered card was not looked at in a
  browser. Its HTML is asserted by
  `TestFiscalProviderPage_ShowsTheSigningStateAndSwitch` (all three states).
  Not checked: dark theme, RTL, long locale, kiosk size. The card reuses the
  existing `.card` / `.chip` / `.btn` styles.
- TDD claims were not re-verified by reverting (no source edits allowed in
  this run). Each breaker test fails against code with no breaker (the ask
  counts would be 5 and 6, not 3).

## Verdict

**Changes required.** Finding 1 (high) must be fixed before merge: the
breaker has to be limited to the case where the probe can close it again.
Findings 2 to 4 should be fixed in the same pass. 5 is cheap to fix while
there. 6 to 8 are accepted or deferred.

## Deferred

- Finding 8 (a manual Test OK should close the breaker): epic checklist line.
- ut-docs `reference/` page for the cloud-signing outage behaviour: one
  line, with the fix PR.

Pre-flight: help topic `cloud-signing-connect.md` updated; docs-shots manifest updated; `en.meta.json` updated (English only); `reference/` page deferred to the fix PR; README n/a (no plan or platform claim); ADR n/a (ADR-0044 D1 / ADR-0056 family, no new decision; the late-signing ban is kept); ut-cloud n/a; review record = this file.

## Fixes after review (orchestrator)

- Finding 1 (high) and 2 (medium): fixed. The breaker and the owner switch now apply only where `fiscalRecoverReachable` holds (flag, market, fiskaltrust active, main till, a status-ask signer): the same gate that shows the provider screen. A running probe ends and clears the pause when the gate stops holding. New test `TestFiscalBreaker_DoesNothingWhereTheProviderScreenDoesNotApply`.
- Finding 3 (medium): fixed. The probe is its own light status "test" (`probeFiscalSigner`): it yields when the owner's Test/Recover holds the lock, runs no network diagnosis and records no last-test result.
- Finding 4 (medium): fixed. The probe goroutine captures its interval and functions when it starts (no package state read later); the probe test is deterministic (a health flag the test flips) and the package targeted tests pass under `-race`.
- Finding 5 (low): fixed. The exit decision and the `probing` flag clear happen under one lock.
- Finding 6 (low): fixed. Only backend-level failures count toward the breaker.
- Finding 7 (accepted) and 8 (deferred): a successful manual Test does not yet close the breaker; the next probe or a switch-on does.
- Deferred: a short ADR amendment of ADR-0044 D1 (known-offline family) in ut-docs recording the breaker and the owner switch.
