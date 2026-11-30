# Review: Register as a new shop asks the cloud first (ut-docs#6424 L4)

- **Change**: WIP snapshot `baa354f78` (universal-till) plus the uncommitted
  ut-docs ADR-0116 D6 amendment. Slice L4 of ut-docs#6424; T2 and the
  approve-time move refusals stay open on the card.
- **Author**: Sonnet 5.5 (Dev subagent). **Tester + Reviewer**: Opus 5.5, one
  combined independent pass (owner asked for one pass), one round.
- **Pre-flight**: till user-visible behaviour → `web/help/en/claim.md` updated
  (the failure sentence); `make docs-shots` n/a (no screen layout changed, only
  the text of a failure result); `reference/` n/a (no reference page states the
  order, grepped ut-docs `reference/` and `docs/reference`); README n/a. Changed
  `en.json` key → `settings.till_registration.new_shop_pending` removed from
  `en.json` and `en.meta.json`, not in `i18n-baseline/key-meta-baseline.txt`, no
  template/Go reference left (the one test hit asserts the *absence* of the
  `new_shop_identity_reset` audit row); translations in ut-translations are left
  to Weblate (ADR-0160). Amended ADR → ADR-0116 D6 bullet added; `adr/README.md`
  index entry unchanged and still correct (status line unchanged); ADR-0199 D2
  and ADR-0222 §9 already agree with the new order, no edit. Review record → this
  file.

## What shipped

| Item | Change |
|---|---|
| `enroll.StartAsNewStore` | Gate → slot → `shopName` (blank → `ErrStoreUnnamed`, zero HTTP) → `registerSend` under a fresh `till-<uuid>` the till has not saved. Any error returns with nothing written (no `noteRegisterOutcome`). On 2xx, under `context.WithoutCancel`: `resetIdentityForPair`, clear the 4 block keys, `adoptRegistered`, `storeLeft(old, new)`, then the signing-key fetch (as `registerLocked`'s tail). Slot held throughout. |
| `register` split | `registerSend` (HTTP only, incl. key_required retry and other-shop check) + `adoptRegistered` (kv, `cur`, terms marker, auto-registered mark, approval-key kick). `register` = send + adopt with `cur.DeviceID`; Reconnect / RegisterNow / run loop behaviour unchanged. |
| `POST /api/enrol/new-shop` | `adopted := status.Registered && DeviceID changed`. Not adopted → `reconnectResultHTML(err)`, no audit, no lock-out clear. The wiped / `new_shop_pending` / `new_shop_identity_reset` branch is gone. "Registered, key fetch failed" branch kept. |
| Docs | ADR-0116 D6 amendment 2026-11-30; `claim.md` failure sentence; code comments. |

## Findings (Opus 5.5, 2026-11-30)

| # | Sev | Where | Finding | Status |
|---|---|---|---|---|
| L1 | L | `internal/pages/settings_page.go:1531-1535` | `before := enroll.CurrentStatus()` is read **outside** the attempt slot, and "adopted" is inferred from a device-id change. If anything else changes the device id while this request waits for the slot (a pending move approved via `move.go:506`, a Pair from another tab, `pair.go:709`), and the new-shop register then fails (e.g. 503), the handler sees `Registered && DeviceID changed && err != nil`, renders "Registered as a new shop … key later", clears the auth lock-out and audits `new_shop_registered` with the wrong store. Narrow race; the old `wiped` check had the same shape. Fix: have `StartAsNewStore` report adoption explicitly (e.g. return a wrapped `ErrNewShopKeyLater` / a `adopted bool`) and branch on that, not on a before/after diff. | open |
| L2 | L | `internal/enroll/enroll.go:719-736` (pre-existing) | The lock-out condition (`tillLockedOutAnonymous`) is checked by the handler before the slot is taken and never re-checked under it. If the heal engine (ADR-0222) holds the slot and recovers the till while the confirmed request waits (up to ~15 s), the request then moves a now-healthy till to a new shop. Pre-existing, not introduced by L4. Fix: pass a re-check predicate (or re-run the gate in the handler after a slot-holding precheck) so the decision is made under the slot; or file as a Backlog line. | open (suggest Backlog) |
| L3 | L | `adr/0116…md` D6 amendment | "…keeps its old identity exactly as it was and **says that nothing changed**": true for `reconnect_failed`/`reconnect_server_error`/`reconnect_other_shop`, but the key-refused, rate-limited, name-required and busy texts do not say "nothing changed". Also the orphan-shop sentence covers only "the till stops between the answer and saving it"; the same orphan arises when the 2xx is lost in transit (timeout / ctx cancel while reading the body), and each retry then creates one more empty shop. Fix: "…keeps its old identity exactly as it was and shows why" and "If the till stops, or the answer is lost, between the cloud's answer and saving it, …". | open |
| L4 | L | `internal/enroll/reregister_5145_test.go` `TestStartAsNewStoreHoldsTheSlot` | Named/commented as "the attempt slot is held across send and commit", but it only proves the slot is taken before the send (it passes on `origin/main` too, as Dev said). Nothing pins that the slot is still held during the commit. Fix: rename to `…WaitsForTheSlot`, or add a cloud handler that tries `acquireAttempt` with a short ctx while answering 2xx and asserts it fails. | open |
| L5 | L | tests | Two design ACs have no test: AC4 second half (ctx cancelled after the 2xx was read → commit still completes; the `WithoutCancel` is only reviewed by reading), and AC7's "approval-key report is kicked for the NEW identity, not the old" (`kickApprovalKeyReport` reads live `cur`; correct by ordering). Fix: a test where the fake cloud cancels the ctx after flushing a 2xx (the commit must land); assert the approval-key POST carries the candidate device id. | open |
| I1 | info | `internal/enroll/enroll.go:1186-1240` | `registerSend` is not strictly write-free: `discovery.ReportedTillID` mints the LAN till id on first read and `approvalkey.Report` creates the till's key file if missing. Neither is the cloud identity, both happen on every register today, and the test snapshots the LAN id first. The doc comment "writes NOTHING locally" overstates; suggest "writes no enrolment state". | open (nit) |
| I2 | info | `internal/enroll/pair.go:253-300` (shared with Pair) | Crash inside the commit: `resetIdentityForPair` clears token/store **before** it writes the new device id, so a crash between those two writes leaves the OLD device id with no credential; the till then re-registers under its old id (ADR-0222 recovery) while the cloud also holds the new empty shop. A crash after the device id write leaves the candidate id without a token = "not registered", and it re-registers that id (the cloud knows it and asks for the key proof the till has). `storeLeft` runs last, so the backup key is never lost early. Same exposure as Pair (ADR-0222 §9); accepted as documented in the design. | accepted |
| I3 | info | `internal/pages/reconnect_5145_test.go` | `TestNewShop_RefusalBeforeTheWipeIsNotReportedOrAudited` keeps the "before the wipe" name, which has no meaning now that the wipe is always last. Nit rename. | open (nit) |
| I4 | info | `web/locales/en.json` `key_refused` | On the new-shop path a double `key_required` (only possible if the cloud already knows the fresh uuid) shows "…or register as a new shop", which the operator just tried. Practically unreachable; no action. | accepted |

Checked and fine: no `cur`, kv, block key, `markTermsSent`, `setAutoRegistered`,
`identityReplaced`, `unsavedToken` or approval-key kick is touched before the 2xx;
`noteRegisterOutcome` is rightly not called (its marks would name a device id
the till never adopted); `register`'s other callers (RegisterNow / run loop via
`registerLocked`, Reconnect) keep the exact same request and adopt order (the only
difference: the response body is closed before the local writes, harmless);
`isAnonymousRegister(ctx)` is false on the operator path, so the name is sent and
`AutoRegistered` is cleared, as before; `WithoutCancel` keeps ctx values;
`storeLeft` runs after the new store is saved, so the off-site backup key is
deleted only once the new identity is committed; the ADR's "12-month retention
removes that shop" matches ut-cloud `internal/registrationretention` (an
unclaimed, unpaid store with no device row left after 12 months is soft-deleted);
no file write / `os.MkdirAll` / `paths.Data` surface in this diff; no secrets or
real shop names in test data; help prose accurate.

## Tester verification

- **TDD re-verified** (reverted `internal/enroll/enroll.go` and
  `internal/pages/settings_page.go` to `origin/main`, ran, restored with
  `git checkout HEAD -- .`):
  - enroll: `TestStartAsNewStoreRefusalLeavesTheOldIdentity` fails in all 9
    subtests (`503`, `500`, `key_required x2`, `429`, `400`, `200 missing token`,
    `200 undecodable`, `connection refused`, `ctx cancelled`) with "kv changed";
    `TestStartAsNewStoreUnnamedShopCallsNothing` fails "calls=0, kv changed=true";
    `TestStartAsNewStoreReportsTheLeftShop/register_fails` fails "left shops =
    [st_old], want []". `TestStartAsNewStoreHoldsTheSlot` passes on old code
    (regression guard, as Dev said; see L4).
  - pages: `TestNewShop_CloudFailureChangesNothing/server_error` fails "identity
    changed … token "tok-old" -> """, `/cloud_unreachable` fails with the
    `new_shop_pending` body. One run on the reverted tree also showed
    `TestNewShop_ConfirmedWipesAndRegistersFirstTime` failing with no message;
    it did not reproduce in 4 further reverted runs nor in `-count=8` on the
    change, so it is not attributed to this diff.
  - Restored: all pass.
- `go test -race -count=1 ./internal/enroll/` ok (31 s);
  `go test -race -count=10 -run StartAsNewStore ./internal/enroll/` ok (no
  timing flake in the 100 ms cancel case);
  `go test -count=8 -run 'NewShop|Reconnect' ./internal/pages/` ok.
- Full `go test -count=1 ./internal/pages/` (no `-race`): ok, 496 s.
- `go vet ./internal/enroll/ ./internal/pages/` clean; `gofmt -l internal/` empty.
- Guards: `guard-i18n.sh`, `guard-i18n-meta.sh`, `guard-help-topics.sh` (only the
  pre-existing non-blocking fa/tr missing-topic warnings),
  `guard-no-native-confirm.sh` all exit 0.
- **Driven run**: not done. The locked-out anonymous state needs a refusing
  cloud; the handler tests drive the real mux route with a fake cloud (500 and a
  closed port), which covers the observable behaviour. No visual surface changed
  (only which existing failure text is shown), so no screenshot was taken.

## Verdict

**Ship after fixes**: L1 and L3 are small and worth doing in this PR (L1 because
the branch was rewritten here and the explicit signal is a few lines; L3 because
the ADR is binding text). L4/L5 are test hardening (do in this PR if cheap).
L2 is pre-existing: file as a Backlog line on #6424's epic. No blocker: the
core guarantee (no local change on any non-2xx, backup key kept) is correct and
proven by tests that fail on the old code.

## Fix round

| Finding | What was done | Status |
|---|---|---|
| L1 adoption inferred from device-id change | `enroll.ErrNewShopKeyLater` (wrapped with the fetch error) returned when registered but the key fetch failed; `settings_page.go` branches on `errors.Is`, no more before/after compare. Test `TestStartAsNewStoreKeyFetchFailureIsReportedAsAdopted`. | fixed |
| L2 gate not re-checked after slot | `reconnectGate` re-run after `acquireAttempt` (early check kept). Test `TestStartAsNewStoreRechecksTheGateAfterTheSlot` (till becomes a replica while waiting; no register call, `ErrReconnectUnavailable`). The enroll-level gate does not see the lock-out itself (that is `tillLockedOutAnonymous` in pages), so the test uses the replica change. The lock-out heal race itself (pre-existing) is **not** closed: added as an open line on ut-docs#6424. | partly fixed, rest deferred |
| L3 ADR-0116 D6 wording | "and shows why"; orphan sentence covers stop or lost answer, one more empty shop per retry, deleted after 12 months. | fixed |
| L4 slot test | Renamed old test `...WaitsForTheSlot`; new `...HoldsTheSlotThroughTheCommit` makes the fake cloud try `acquireAttempt` while answering and asserts it fails. | fixed |
| L5 ctx cancelled after 2xx | `TestStartAsNewStoreCommitsAfterTheCallerGoesAway` cancels from the handler after writing. Not fully deterministic (client may see the cancel before reading the body), so it asserts either fully committed or fully untouched. Approval-key report carrying the new device id: not cheap (asynchronous hook). | accepted (partly) |
| I1 registerSend doc | "writes no enrolment state" and what it may touch. | fixed |
| I3 test name | Renamed to `TestNewShop_UnconfiguredEndpointIsRefusedWithoutAReportOrAudit`. | fixed |

Commands: gofmt -l internal/ clean; go build ./... ok; go vet enroll+pages ok; go test -race ./internal/enroll ok; go test ./internal/pages -run 'NewShop|Reconnect|Settings' ok.

## Orchestrator check of the fix round

One review round (complexity:medium): the fixes were read against the findings by the orchestrator, not re-reviewed by a model. `go test -race -count=3 ./internal/enroll/ -run StartAsNewStore`, `go test ./internal/pages/ -run 'NewShop|Reconnect'`, `go vet`, `gofmt` and the guards `fixed-dates`, `i18n`, `i18n-meta`, `help-topics` and `data-access` pass. L5's ctx test accepts either outcome (fully committed or fully untouched) because the client may see the cancel before it reads the body. It proves there is no half state, but it does not prove the commit always happens. Accepted.

Deferred (open lines on ut-docs#6424): the L2 lock-out re-check under the slot, and the approval-key report assertion from L5.
