# Urgent payment plugin fixes install by themselves (ADR-0287)

**Date**: 2026-12-24. **Independent review**: pending.

## What changed
- `internal/plugins/urgent.go`: reads the marketplace's urgent list and decides on the downloaded, verified manifest (same id, exact version, payment type, newer, our publisher signature, till new enough, no added permission).
- `internal/pages/plugin_urgent*.go`: the loop, the state (`plugin_urgent.state`, this till only), the notice on Plugins.
- `internal/switchgate`: holds back changing requests for the seconds of a switch. `WasmRuntime.TryHoldPlugin` does the same for calls into the plugin.
- `internal/data/plugin_open_payment_repo.go`: payments and refunds of a plugin without a final state.
- An additional till follows the main till as before, but switches an urgent payment version only while idle.
- A manager's rollback is remembered. Status bar chip, texts, help, changelog. No migration.

## Risks to check (payments, code that installs itself)
- **Gate in front of every changing request** (`init.go`). A request waits at most 20 seconds and is then refused, never run (review M2). Look for a long-running request that would keep the gate from closing (the update then only waits), and for money moved outside a request or `tillRestartBlocker`.
- **What counts as open**: `tillRestartBlocker` plus the payment leg journal (every state that is not final) plus any tap payment that waits for a manager, of any provider.
- **Going back**: health means installed, not marked broken, module loaded, tender still there. It does not prove that the provider answers.
- **Trust**: without the publisher key in the build, or without `publisher_signature` on the release, nothing installs. Both are missing today, so shops only see the notice.
- **Additional till**: it checks that the module compiles before the switch, but has no return step of its own afterwards.
- **Footer chip**: the urgent text replaces the ordinary plugin-update chip and keeps its class, so the footer-chip guard (ADR-0193) sees no new chip. It is a state (something waits), not an event.
- A dev build (`devplugins`) accepts the id prefix alone, as in ADR-0266.

## Tests
- Red first: `internal/switchgate` (`undefined: Gate`). The code in `internal/pages` and `urgent.go` was written before its tests; the tests were then checked by breaking the code: gate, second look after closing, open payment, rollback memory, publisher check, additional till, failed version. Each break made a test fail. Removing the permission check in `urgent.go` alone does not fail the page test, because the installer's own consent check refuses too; `internal/plugins/urgent_test.go` covers it.
- Not done: a real till, a real card machine, a real power cut during the switch, browser tests and screenshots.

## Independent review 2026-12-25 and fixes
The review found one High and several Medium and Low findings. All three repos may merge with the switch off once these are fixed. Each fix is a new commit with its failing test first.
- **H1 (High), fixed**: the check compared permission rows only, so a version with a new hook and a second tender installed by itself. `plugins.UrgentManifestChanges` now compares the whole manifest. Lists of rights (permissions, provider permissions, hooks, provides, schedules, hosts, link hosts) may shrink but never grow. Every other field must be identical, except version, texts, signatures, digests and `min_pos_version`, and that includes entries, settings, db, migrate_settings, runtime, channel, connect and limits. A field added to the manifest later therefore blocks until somebody decides it is harmless. Refusal code `permissions`, so a manager decides.
- **M1, fixed**: an additional till now waits for idleness on every version change of an active payment plugin, also when the version is not on its list. The idle check still runs before the download.
- **M2, fixed**: at its limit the gate refuses: 503, `X-UT-Payment-Switch: 1`, `Retry-After: 5`, and the text "The payment plugin is updating. Try again in a moment." (`pos.error.plugin_updating`, shown in `#pos-alert`). A request never runs while a switch still runs. A switch that keeps the gate closed longer than 15 s (`urgentSwitchBudget`, below the 20 s wait) is given up, and the old version comes back on both the main and the additional till. The gate-closed time is logged on every switch and stored as `gate_closed_ms` in the audit entry.
- **M3, fixed**: an urgent version whose db block, settings migration or data migration files differ from the installed version is refused (`UrgentMigrationsChanged`) and goes the manual way. ADR-0287 section 4 is corrected.
- **M4, accepted**: with the switch off, the till still asks the list every 15 minutes, and changing requests still pass the gate middleware (an uncontended mutex when no switch runs). Written in ADR-0287.
- **L1, fixed**: the open-payment check also finds the plugin's tenders through `plugin_entries` (method id = entry key).
- **L2, fixed**: a failed fetch clears the list, and a list older than 30 minutes counts as no list.
- **L3, fixed**: only a version that does not load is given up for good. A read error or a slow switch is tried again, at most 3 times in all for one version, and the count is saved, so there is no install loop. Because of this rule, the reviewer's `TestRev_FailedVersionIsNotRetriedAfterRestartOrRemark` (a health check that times out) now fails by design. `TestUrgent_RepeatedGivenUpSwitchStopsAfterThreeTries` replaces it.
- **L4, fixed**: there are now tests for the surviving mutants M12, M14 and M16. Each fails when its mutant is applied again (evidence: `urgent-review-mutants.txt` in the session scratchpad).
- **L5, fixed (till side)**: the plugin settings report lists an active payment plugin even without settings, with an empty list, so the cloud's missing list sees its version.
- **L6, done**: when the `payment_holds` table exists (held payments, PR 3143), a hold of one of the plugin's tenders in any state other than captured, released, gone or declined counts as open. Money held on a card is open until it is captured or released. `TestUrgent_HeldPaymentBlocks` builds the table itself, so it runs today and keeps working after PR 3143 merges.
- **Trust facts**: our publisher key already exists (ut-infra #200, a Key Vault secret mounted on the cloud). The cloud signs at staff approval (ut-cloud #1456). Signing inside plugin pipelines was rejected by the owner on 2026-12-23. The till gets the public key at build time from branch `feat/8428-publisher-key-ldflags`. The owner accepted ADR-0287 on 2026-12-24.
- **Red runs**: build failures `undefined: UrgentManifestChanges` and `undefined: Gate.Wait`/`Refuse`. Then 7 page tests failed on behaviour (M1, M2, L1, L2, L3, L5, L6), and later the retry cap failed with "still tried again after 3 given-up switches".
- **Still not tested**: the sale-screen alert in a browser, a real slow switch on a Raspberry Pi, and the held-payments table from PR 3143 itself (the test uses a stand-in table with only the id, method_id and state columns).

## Round 2 review 2026-12-25 and fixes (follow-up branch `feat/urgent-plugin-updates-r2`, based on 3dbca2c13)
- **R1, fixed**: the switch ends AT the limit. A clock that starts when the gate closes cancels the install context at `urgentSwitchBudget` (15 s), so the installer stops at its next step. An unfinished switch is undone: the old version is put back if the new one got in. The gate is closed for the limit plus the restore. Both times are logged and stored in the audit entry (`gate_closed_ms`, `restore_ms`). The cancel is cooperative: a step already running, such as a file move or the plugin reload, finishes first. The restore has no hard cap of its own, because cutting a restore short would leave a half-switched plugin. It is measured instead.
- **R2, fixed**: the additional till has the same saved count of 3 tries. After that it stops and downloads nothing more.
- **R3, fixed**: a slow give-up never fails a version for good. The till stops trying by itself and raises the manager notice (wait code `quiet`: "A payment update is waiting. Install it when the till is quiet"). The same notice follows 3 failures for other reasons. Only a load failure is final.
- **R4, fixed**: `GET /api/plugin-switch` tells the sale screen whether a switch holds the gate. A changing htmx request that has waited 2 s asks it and shows "The payment plugin is updating. This takes a few seconds." in `#pos-alert`. This is script only, so the golden pages are unchanged. It was not tested in a browser.
- **R5, fixed**: hooks, hosts, link hosts, schedules and provides must be identical between versions. Only permissions may shrink. A version with a duplicate hook or permission is refused.
- **R6, fixed**: the raw manifest JSON is compared on the keys the struct does not read, so an unknown key that is added, removed or changed blocks. The allow-list is `locales` and `countries`. The plugin repos also use `connector` and `resources`; those block if they change.
- **R7, done**: `TestUrgent_ChangedDataMigrationsWaitForAManager` (N07) and `TestUrgent_AdditionalTillGoesBackAfterASlowSwitch` (N17).
- **Red runs**:
  - the switch ran 10.29 s against a 300 ms limit (R1);
  - "tried again by itself after a slow switch" (R3);
  - "the migration check was not called" (N07);
  - "installed 1.14.0 although it drops a hook" (R5);
  - "downloaded again by itself after a slow switch" (N17);
  - "kept trying" (R2);
  - "closed gate: false" (R4);
  - `undefined: UrgentRawManifestChanged` (R6).

## Round 3 review 2026-12-25 and fixes (same follow-up branch)
- **Stuck switch, fixed**: a restore can hang, for example on the plugin lock held elsewhere. A watchdog in `timedOpen` fires 30 s after the gate closed (`urgentStuckAfter`) if it is still closed. It then writes an error log (which also flows into the heartbeat's problem list), an audit row `plugin_urgent_update_stuck`, and the manager notice (wait code `stuck`, shown in the status bar chip and on Plugins). Refusals and `GET /api/plugin-switch` then say "The payment plugin update is stuck. Restart the till." (en, tr, ar, fa). When the switch ends, the gate opens and the ordinary sentence comes back.
- **Who is refused while stuck: everyone, cash included.** I could not prove that a cash-only sale never reaches the plugin. Completing a sale fires events into plugins, and the payment plugin's hooks wait on the switch's hold, so a cash sale could hang inside the request. Changing requests therefore stay refused, and ADR-0287 §4 says so.
- **Every changing fetch, fixed**: a `window.fetch` wrapper starts the 2 s question for raw calls (the Pay button's `/api/pos/tender`, the plugin camera identify), next to the htmx listener. I checked it in Node with a stub window; it was not tested in a browser.
- **Nested unknown keys, fixed**: the raw comparison now finds unknown keys at any depth, inside entries, hooks and settings. It parses the manifest, writes it back and keeps what the struct did not read.
- **Tests for the surviving mutants**: T03 and T05 (`TestUrgent_SlowAfterTheFilesAreSwitched`, the reviewer's probe), T12 (`TestUrgent_RawManifestCheckIsCalled`) and T16 (`TestUrgent_MainTillFailureAfterTheGateCounts`). Each fails with its mutant applied. The rig now uses the till's real gate (`newSwitchGate`).
- **Correction**: `GET /api/plugin-switch` is on the demo **deny** list, not the allow-list as I reported in round 2. Deny is right: a demo till never switches a payment plugin.
- **Red runs**: "no audit row for a stuck switch", a refusal while stuck that read "a payment plugin is updating", "called=false installed=1.14.0" (T12), and nested unknown keys accepted (3 cases).

## Round 4 review 2026-12-25 and fixes (branch `feat/urgent-plugin-updates-r4`, based on 559d1b312)
- **Stuck, restart, stuck: fixed.** When the watchdog fires, it saves at once that the version waits for a manager (as `quiet` does) and counts the try. After a restart the till does not try the same version again by itself (`TestUrgent_StuckVersionIsNotRetriedAfterARestart`).
- **What a restart does, corrected.** The restart puts the earlier version back only when the restore hung after the database had already gone back. When it hung before that, the restart finds the new version installed, checks it, and keeps it if it is healthy; this is the power-cut rule, kept on purpose (`TestUrgent_RestartKeepsAHealthyNewVersion`). The manager notice (en, tr, ar, fa), the help and ADR-0287 §4 now say: "After a restart the till checks the plugin: it keeps the new version if it is healthy, otherwise it goes back to the earlier one."
- **The stuck notice is cleared at start-up**, not at the next tick. It becomes the `quiet` notice when the version still waits on the installed version, and goes away otherwise. The reviewer's probe "stuck, then it ends by itself" is kept as `TestUrgent_StuckSwitchThatEndsTakesTheNoticeAway`.
- **Red run:** "tries after the watchdog = 0, want 1", "after start-up the notice still says stuck", and "tried again after the restart: downloads 2 -> 5". The two behaviours that were to stay (keep a healthy version, notice goes away when the switch ends) passed before and after.

## Reviewer finding 2026-12-25: flaky slow-switch test (3166, 3170)
- **Fixed in the code**: `TestUrgent_SlowSwitchIsGivenUp` failed in 5 of 40 runs, because a give-up faster than 1 ms rounds both times to 0 and the undone audit row then left out `gate_closed_ms` and `restore_ms`. `auditUrgent` now always writes both on `plugin_urgent_update_undone`, 0 included. Other actions are unchanged.
- **Red runs**: `-count=200` before the fix failed 42 of 200 on this machine ("audit … does not say how long the gate was closed"). The new `TestUrgent_UndoneAuditAlwaysCarriesTheTimes` failed with `undone audit {"from":"1.13.0","reason":"test","to":"1.14.0"} leaves out a time under a millisecond`. After the fix: 0 of 200, twice, on this branch and 0 of 200 on the round-4 branch.
- Screenshot record: `plugin_urgent.go` changed (audit only, no pixel), manifest entry refreshed with `write-manifest.js`.
