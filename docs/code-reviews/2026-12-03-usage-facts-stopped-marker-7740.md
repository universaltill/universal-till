# Review (rounds 1–3; APPROVED 2026-12-05) — usage facts stopped marker, till side (ut-docs#7740)

> **Final status (2026-12-05, lane:cloud-41):** round 2 (Fable, scoped to c795e0d6 + merge cc9b5fd4) found M-A, M-B, M-C, L-A, L-B; round 3 (Opus, scoped to the round-2 fixes) found one Medium (additional-till backfill) and two Lows, all fixed and re-verified (no findings). Mergeable once CI is green. The status lines below are historical.

Date: 2026-12-03 · Lane: lane:cloud-41 · Author model: Sonnet · Reviewer model: Fable
Status: **not mergeable yet.** Round-1 findings below are open; the next cycle fixes H1 and
M1–M3 (or records an owner/legal acceptance), re-runs the gate, gets a scoped round-2 review,
then merges. After this PR merges, re-pin ut-cloud `internal/claims/tillsettingsregistry.json`
byte-identically to `docs/till-settings-registry.json` (new never-tier `registration.stopped_at`).

Cloud half already merged: ut-cloud#1281 (acks `usage_facts_stopped_ack`, blanks unclaimed shops).
Tester (round 0): PASS on behaviour; 13 mutants, 11 killed (2 equivalent); notice text wraps cleanly
at 1024x600 and 390px; `/help/claim` renders. Its one finding (registry shortcut) is fixed.

Pre-flight: help `web/help/en/claim.md` updated; `en.json` key text + `en.meta.json` updated
(English only); registry regenerated (mirror re-pin deferred → after merge, this card);
translated help (de, tr, ar, fa) deferred → follow-up; reference docs → ut-docs branch
`docs/7740-usage-facts-stop-blank`; README n/a.

---


Reviewer: independent subagent (Fable). Worktree only; nothing committed, tree left clean.
Verdict: **CHANGES REQUESTED** — one High (H1) must be fixed before merge; M1-M3 should be fixed or explicitly accepted by the owner/legal, because they touch what the notice and help text promise.

## Gate run (all in the worktree)
- `go build ./... && go vet ./...`: clean.
- `go test -race ./internal/cloudsync/... ./internal/enroll/... ./internal/shopdetails/...`: ok (200s / 37s / 1s).
- `go test ./internal/pages/ ./internal/data/ -run 'Registry|Settings|Catalogue|7740|Registration|Notice|Stop'`: ok.
- guards: guard-i18n, guard-i18n-meta, guard-fixed-dates, guard-data-access, guard-compliance-claims, guard-core-neutral, guard-help-topics: all rc=0. `gofmt -l internal/`: empty.
- Not run: full `go test ./...`, golangci-lint, shellcheck, remaining ci.yml guards, e2e.

## TDD claims re-verified (mutate, run, restore)
| Mutation | Result |
|---|---|
| forced POST over 304 disabled (cloudsync.go:630) | KILLED by TestTick_StopPending_ForcesPostOver304 ("POSTs = 1, want 2") |
| honesty guards bypassed when stopped (sync_gate.go:113-116 -> return true) | KILLED by TestStartupCheckinAllowed_StopPending (dev build, demo) |
| stamp not written on stop (registration_card.go:92) | KILLED by TestRegistrationStop_WritesStampAndKicksCheckin |
| `force` not passed to takeStartupCheckin (cloudsync.go:597) | KILLED by TestTick_StopPending_StartupDueSameDay ("POSTs=0") |
| stamp comparison in applyUsageFactsStopAck disabled (cloudsync.go:1991) | **SURVIVED**: TestPushSync_StampChangedMeanwhileKeeps still passes (see L1) |

## Findings

### H1 (High) — the new start-up "stop delivery" check-in sends the full report (shop name, till name, staff, LAN address) from a stopped till that is unpaid but not auto-registered
`internal/cloudsync/sync_gate.go:107-120` + `internal/cloudsync/cloudsync.go:1776-1777,1856-1864`.
`minimal` is `AutoRegistered && (!paid || stopped)`. A till registered before ADR-0200 (lazy/anonymous registration), or claimed/paired, has no auto mark, so `startupCheckinAllowed` falls to `return true` and the report is the full one. Before this diff a stopped till made no start-up check-in at all (`Stopped -> false`); now it makes one on its own while the stop is pending.
Reproduced with a temporary probe (kept at `.../7740/review-till-probe_test.go.txt`, not in the tree): unpaid, `registration.auto_registered=""`, stopped, pending -> `startupCheckinAllowed=true` and the device report was
`{"name":"Front Counter","store_name":"Corner Shop","users":[{"display_name":"Maria K.",...}],"lan_address":"192.168.1.30:...","till_settings":{"invoice.seller_vat_no":...,"receipt.footer":...},"roles":[...],"quick_buttons":[...],"usage_facts_stopped":true,...}`.
So the till, on its own, right after the shop objected, sends the names and staff data the notice says it stops sending ("stops sending your shop name, till name and city, and stops reporting on its own"; help: "that is the only thing it sends on its own"). The cloud strips names on the eligible 402 path, but the till still transmits them, and the cloud 200 path does not strip (cloud review item 2). The same full report also goes out through the new `requestOperatorCheckin` kick at the moment of stopping.
Fix: a check-in that exists only to deliver the objection must carry the allow-list. Either (a) in `buildSyncRequest` make the report minimal-without-names whenever `stopped && unpaid` and the tick was let through only by `startupDue`-via-pending (pass a flag from `tick`), or (b) simpler and stricter: `minimal := (AutoRegistered && (!paid || stopped)) || (stopped && !paid && StopReportPending)`. Add the test case "stopped, unpaid, not auto-registered: report has no name/store_name/users".

### M1 (Medium) — no bound when the cloud never acks: a check-in at every start forever, and a full POST every tick on a paid till
`sync_gate.go:107-110`, `cloudsync.go:596-597,630-632`.
The cloud does not ack a legacy shared-token caller (`stopMarked`: `!caller.Legacy`, ut-cloud `stores_usage_facts_stop.go:23`), an older/self-hosted cloud, or when the blank/eligibility lookup errors. Then:
- unpaid stopped till: one POST per start, every start, indefinitely (probe: 5 starts, same day and version -> 5 POSTs). That is the pre-ADR-0200-d6 behaviour the stop switch exists to end, and contradicts help ("tells the cloud once").
- paid stopped till: `plan.post = true` on every tick, i.e. a full POST every 2 minutes (tickInterval) instead of the 10-minute floor (checkinFloor), for as long as the stop stays unacked: 5x the POST load from every such till.
The force over a 304 buys little: the marker changes the state hash so the first tick after the stop POSTs anyway, and the 10-minute floor POST carries the marker and can record the ack.
Fix: pace it. Force over a 304 at most once per process start per stamp (in-memory), then let the floor retry; and cap the start-up allowance (e.g. a per-till `registration.last_stop_attempts` counter or "not after N starts / 30 days since stopped_at"), or have the cloud ack legacy callers as "not eligible". Record the decision in the ADR-0200 amendment.

### M2 (Medium) — the one start-up attempt is spent on a transport failure, so "at the latest the next time it starts" is not true
`sync_gate.go:141-154`: `takeStartupCheckin` disarms before the POST. Probe: first tick 15 s after boot with the network not yet up (Wi-Fi till) -> connection refused; network back in the same start -> 0 POSTs, stop still pending until another restart. Acceptable for the version ping it was built for, weak for a GDPR objection that help promises is delivered "as soon as it can reach it (at the latest the next time it starts)".
Fix: when `force` is true, re-arm (or do not disarm) if the POST got no answer (no 2xx/402), still bounded by the existing one-hour `startupCheckinWindow` and the scheduler's backoff. Or soften the help sentence.

### M3 (Medium) — the stop kick ignores the honesty guards that the start-up path keeps
`internal/pages/registration_card.go:101-104`. `requestOperatorCheckin` opens the 2-minute window unconditionally; inside a window `tick` POSTs with no `ReportingAllowed*` test. An auto-registered till that would be refused at start-up (country now on the deny list, notice not shown, dev build with credentials, demo) contacts the cloud the moment the operator switches "Send usage facts" off. The task statement lists the guards as kept; they are kept only for the start-up route. (Same shape as the tier-2 withdrawal precedent, `shop_details.go:302`, which is pre-existing.)
Fix: kick only when `!enroll.AutoRegistered || ReportingAllowedIgnoringStop` says yes; add the test.

### L1 (Low) — stamp/Stopped checks in applyUsageFactsStopAck are redundant and the test named for them does not pin them
`cloudsync.go:1988-1993`. The ack value embeds the request's stamp (`"acked:"+req.stopStamp`), so an ack for an old stop can never satisfy a new stamp whether or not lines 1988-1993 exist; the mutant survives. Behaviour is safe by construction (no "pending cleared on a wrong/old ack" found). Either delete the two checks or make the test assert the stored value (`registration.last_stop_ack` unchanged).

### L2 (Low) — stamp has one-second resolution and is owned by the handler only
`registration_card.go:92`. (a) stop, ack, resume, re-stop inside the same second gives the same stamp -> not pending, though the resume may have re-sent names. (b) Mixed versions during a rollout: an older additional till writes only `registration.stopped` through the main till, so resume leaves the old stamp and a later re-stop from that till reuses an already-acked stamp -> never pending. (c) stop=1 posted while already stopped re-stamps and re-opens a pending stop (one extra report per tap). The marker still rides every report the till does make, so impact is a missed forced delivery, not a wrong ack.
Fix: `time.RFC3339Nano`; do not re-stamp when already stopped; and clear `registration.last_stop_ack` in `tick` whenever the till observes `!Stopped` (cheap local read before the gate), which removes the dependence on the stamp being rewritten.

### L3 (Low) — ack ignored when the 200 body exceeds 64 KiB
`cloudsync.go:1977`: `len(body) > cloudErrorMaxBytes` returns early on the success path too. A paid till whose answer carries a large directive batch stays pending and (with M1) force-POSTs again next tick. Transient; drop the size test for the 200 path or decode only the one field.

### L4 (Low) — stop set on an additional till is not delivered by the main till until its next start
`registration_card.go:104` kicks only the till the switch was pressed on; the main till's `/api/sync/settings/apply` does not kick. On a replica without its own cloud credential the kick is a no-op (`tick` returns at `HasCredentials`), so the cloud keeps the names until the main till restarts. Fix: kick `CloudSyncNow` on the main when an applied batch turns `registration.stopped` to true (follow-up card is fine).

### L5 (Low) — test gaps
`TestStartupCheckinAllowed_StopPending` covers dev build and demo only; never-register, setup incomplete, notice not shown, deny country and replica are untested for the stopped path (they hold by construction through `reportingAllowedWith`, but a later edit to `ReportingAllowedIgnoringStop` would not be caught). No test for a non-auto-registered stopped till (H1), nor for a kick on stop under a guard (M3).

### L6 (Low) — translated help topics now stale
`web/help/{de,tr,ar,fa}/claim.md` still carry the old "stopping does not delete" paragraph (help topics are committed in-repo, not Weblate; `guard-help-drift.sh` only warns). Under-promising, so not a blocker; needs a follow-up card. The Weblate translations of `registration.notice.v3.stop_hint` likewise still tell the shop to email support until re-translated (legal key).

## Checked and found fine
- Pending cleared on a wrong/old ack: not possible (see L1); ack ignored for a report without the marker, on 5xx, on transport errors, on 200/402 without the field (tests + reading).
- Race switch handler vs in-flight POST: settings are saved before the kick; a kick arriving during a tick runs exactly one more tick; `closeOperatorWindow(windowSeen)` is a CAS on the deadline read at tick start, so the window the handler opened survives a 402 of the earlier POST.
- Shop-wide vs per-till: `registration.stopped_at` falls under the `registration.stopped` shop-wide prefix (sync_admin_repo.go:2414), `registration.last_stop_ack` under per-till `registration.last_` (:829); resume writes `stopped=false` + empty stamp in one batch, so an additional till that pulls after a resume holds no stop. No stale-second-till-keeps-stop path found.
- Marker: a bare bool; the stamp is not sent; absent when not stopped (paid and unpaid); present in minimal V2, minimal V3 and full; changes the state hash.
- Start-up allowance for an auto-registered till: dev build / demo refuse (tested); never/setup/notice/country/replica refuse by construction.
- Repo rules: no raw SQL outside internal/data; no migration; no new file write or path (no MkdirAll / paths.Data issue); no showModal, no modal blocker, switch response never waits on the network; only en.json + en.meta.json touched, placeholders unchanged, `review: legal` kept; no fixed dates in the new tests (stamps are opaque strings); test data generic ("Front Counter", "Corner Shop"); no secrets.
- Registry: `registration.stopped_at` tier never, not writable/remote-writable, `docs/till-settings-registry.json` regenerated (data registry tests pass). ut-cloud must re-pin `internal/claims/tillsettingsregistry.json` byte-identically in the same session (manifest-contract-guard).

## Round-1 fixes (lane:cloud-41, 2026-12-03 16:30 UTC) — reviewed in round 2 (below)

Author: Sonnet subagent. Round 2 (scoped to these fixes) still to run before merge.

Tests: internal/cloudsync/usage_facts_stopped_7740_bounds_test.go (new), usage_facts_stopped_7740_test.go (stamps now real timestamps), internal/pages/registration_card_test.go.

- H1: cloudsync.go buildSyncRequest `minimal := (Auto && (!paid||stopped)) || (stopped && !paid && StopReportPending)`.
  Test TestBuildSyncRequest_StoppedUnpaidNotAutoRegisteredPending_NoNames (mutant of the new clause killed). Covers the operator-kick path too (same builder).
- M1 (exact bound for the ADR note):
  (i) a pending, unacked stop forces a POST over a 304 at most ONCE per process start per registration.stopped_at stamp
      (in-memory `stopForcedStamp`, sync_gate.go; reset by armStartupCheckin). After that the 10-minute checkinFloor POST carries the marker.
      Test TestTick_StopNeverAcked_ForcesOver304OncePerStamp (6 ticks -> 2 POSTs; floor -> 3; new stamp -> one more forced).
  (ii) the start-up "stop delivery" allowance (startupCheckinAllowed -> objectionAllowance) ends 30 days (stopAllowanceWindow) after
      registration.stopped_at; unparseable/empty stamp = expired (no forced start-up). A pending tier-2 withdrawal keeps its own allowance (unbounded, unchanged).
      Tests TestStartupCheckinAllowed_StopAllowanceExpires, TestTick_StopPending_ExpiredAllowance_NoStartupCheckin.
  L2a: writer now time.RFC3339Nano (registration_card.go); reader parses RFC3339Nano (accepts whole-second stamps too).
- M2: cloudsync.go tick: if the forced start-up check-in (startupDue && pending) fails without an HTTP answer (not a statusError), the armed time is restored
  (CompareAndSwap(nil, startupArmed)); same startupCheckinWindow (1 h from Start) and scheduler backoff. Test TestTick_StopPending_TransportErrorRearmsStartup.
- M3: pages/registration_card.go: kick only if ReportingAllowedIgnoringStop ok || !AutoRegistered. Test TestRegistrationStop_AutoRegisteredUnderRefusingGuard_NoKick (dev build).
- L1: TestPushSync_StampChangedMeanwhileKeeps asserts last_stop_ack unchanged.
- L2c: repeated stop keeps stamp. Test TestRegistrationStop_WhileStopped_KeepsStamp. (L2a done; the "clear ack when !Stopped" part of L2 skipped: not asked.)
- L3: applyUsageFactsStopAck no longer skips bodies > cloudErrorMaxBytes (postBody already holds the whole body; only the one field is decoded). Test TestPushSync_AckInLargeBodyStillCounts.
- Help: web/help/en/claim.md "tells the cloud once ... at the latest the next time it starts" -> "keeps trying when it starts (for up to 30 days) until the cloud confirms; that notice, with no names, ...". en.json stop_hint unchanged (does not over-promise). No registry change.
- Skipped: L4, L5, L6 (follow-ups).

Gate run by Dev: gofmt clean; go build ok; go vet clean (cloudsync, pages, enroll); `go test -race` cloudsync/enroll/shopdetails pass; pages and data pass without -race (both hit the 600 s timeout under -race on a 4-CPU box; data untouched); guards i18n, i18n-meta, fixed-dates, data-access, help-topics, compliance-claims, core-neutral rc=0. Not run: full `go test ./...`, golangci-lint, the other ci.yml guards, e2e. TDD: tests written first and seen failing; only H1 mutation-checked.

## Round-2 fixes (lane:cloud-41, 2026-12-05)

**M-A (H1 on the withdrawal route).** `objectionAllowance` lets a stopped till
check in at start for a pending tier-2 withdrawal, but `minimal` in
`buildSyncRequest` only covered `StopReportPending`: an unpaid, not
auto-registered till with an acked stop and a failed withdrawal kick sent the
full report (name, store_name, users, LAN address, till_settings). Fix:
`minimal` now uses `stopped && !paid && objectionPending(...)` (stop or
withdrawal). Test: `TestBuildSyncRequest_StoppedUnpaidAckedStopWithdrawalPending_NoNames`
(seen failing first: report carried name, store_name, users, lan_address,
till_settings; passes after).

**M-B (empty `registration.stopped_at`).** The 30-day start-up bound treated an
empty stamp as expired, dropping delivery for tills stopped before this
release, stops written by an older additional till, and repeated stops (L2c).
Fix: `backfillStopStamp` (sync_gate.go, called from `startupCheckinAllowed`
while stopped, i.e. every tick) writes now into `registration.stopped_at` at
most once: only while the stop is unacknowledged and the stamp is empty, and
only on the main till (round 3). The report sends and the ack compares
that same stored stamp (cloudsync.go ack re-reads it), so they stay
consistent; an already-acked stop is not re-stamped. The `enroll/auto.go`
`StopReportPending` comment was updated and stays true. Tests:
`TestStartupCheckinAllowed_StopAllowanceExpires/legacy,_no_stamp_(first_seen_now)`
(case changed from false to true) and
`TestStartupCheckinAllowed_LegacyStopBackfillsStamp` (stamp backfilled with
now, ack against it settles, no rewrite). Both seen failing first
(`startupCheckinAllowed = false, want true`; passing after).

## Round-3 fixes (2026-12-05)

- **M (additional till backfill).** `registration.stopped_at` is a shop-scope
  key: the stop handler writes it through to the main till and admin pulls
  overwrite it on additional tills. A local backfill on an additional till
  could be overwritten after its ack, restarting the 30-day window and
  forcing repeated POSTs without bound. `backfillStopStamp` now returns when
  `sync.primary_url` is set; only the main till stamps, the stamp reaches the
  others by sync. Test: `TestStartupCheckinAllowed_AdditionalTillDoesNotBackfillStamp`
  (seen failing first: the additional till wrote a stamp).
- **L (wording).** "Once at start-up" was wrong: the check runs every tick;
  the write happens at most once (empty stamp, main till). Comments and the
  M-B text corrected.
- **L (test).** `TestBuildSyncRequest_StoppedUnpaidAckedStopWithdrawalPending_NoNames`
  now asserts the withdrawal still goes out (`shopdetails.IsWithdrawal`), with
  the `withdrawBlock` hook (the old `sharedBlock` hook never produced one).

## Round-2 review (Fable, 2026-12-05) — outcome

- Round-1 items: H1 partly fixed (withdrawal route open → M-A), M1, M2, M3, L1, L2a, L2c, L3 fixed; L4–L6 stay follow-ups.
- **M-A** (withdrawal check-in from a stopped unpaid till sent names): fixed in 7e2d2f41.
- **M-B** (empty stamp counted as expired): fixed in 7e2d2f41 (first-seen stamp, main till only after round 3).
- **M-C / L-B** (stop wording over-promised, dropped the email route; "stops reporting on its own"): legal ruling 2026-12-05 in ut-docs `legal-reviews/2026-12-02-shop-names-location-contact-7716.md` s.6b — new wording keeps the email route, non-material, `checkin-notice-v4` kept; applied in e911820f to `registration.notice.v3.stop_hint`, `notice.read.stop`, `notice.read.stop_wizard`, help `claim.md`.
- **L-A** (30-day bound trusts the wall clock): accepted residual — a wrong clock can only lengthen or shorten a bounded, name-free delivery.
- Merge cc9b5fd4: resolution correct (402 path keeps both answers).
- TDD re-verified by the orchestrator: reverting the M-A line fails `TestBuildSyncRequest_StoppedUnpaidAckedStopWithdrawalPending_NoNames`; restored, passes.

## Round-3 review (Opus, 2026-12-05) — outcome

Medium (additional till backfilled a shop-scope stamp locally → unbounded re-delivery) and two Lows fixed in 4c476e12; re-verified, no new findings.

## New keys for the changed legal texts (2026-12-05)

CI `locale-render-audit` failed: a changed English value on an existing key is never "lagging" (ut-docs#5583 rule), and a stale German translation of an older legal text must not show anyway. The changed texts move to new keys: `registration.notice.v4.stop_hint` (was `registration.notice.v3.stop_hint`), `notice.read.stop_v2`, `notice.read.stop_wizard_v2`; meta carried over (`review: legal`), templates and tests renamed. Text unchanged from the legal ruling.
