# Review: relay custody, provider connect and neutral card readers (universal-till)

Date: 2026-12-17. Reviewer: independent review agent (Opus 5.5, not the author).
Scope: uncommitted work in `wt-till-stripeapp` (branch `feat/stripe-app-connect-till`, `git diff HEAD`, 278 files):
`internal/paybroker` (relay.go, custody.go, apptill.go, credential.go, paybroker.go), `internal/plugins/wasm_paybroker*.go`,
`wasm_runtime.go` (relay deadlines, PIN approval), `internal/pages/provider_connect.go`, `provider_credential.go`, `tap_gate.go`,
`card_readers_page.go`, `internal/devicepay`, `internal/cardreaders/listinfo.go`.
Task: owner order "finish and deploy Teya" (ADR-0261, draft ADR-0265/0266): pairing by 6-digit code, sale, cancel, refund through the cloud relay.

**Unrelated change riding on this branch:** the receipt long-name wrap (`internal/print/escpos.go`, `internal/print/paper.go`,
`internal/pages/receipt_paper.go` and their tests) is not part of this task and was not reviewed here. The branch also carries
other unrelated work (customer field, time grid, cash given, on-screen keyboard, key pull, sales mirror, android keyboard);
split them into their own PRs or review them separately.

## Findings

| # | Severity | Where | Failure scenario | Status |
|---|---|---|---|---|
| T1 | High (must fix before go-live) | `internal/pages/pos_api.go:786-794`, `internal/pages/refund_page.go:1326-1331, 1924-1935`; `internal/plugins/wasm_runtime.go:193` (30 s gate) vs `internal/paybroker/paybroker.go:36` (`Timeout` 15 s per call) | The known "gate timeout shows declined" is a live money bug for a relay terminal. The plugin makes several relay calls of up to 15 s each (a lost start is repeated), so a slow link can hit the 30 s kill. On a first attempt core records the leg DECLINED (only an already-locked tender is treated as unknown), while the payment request stays on the Teya machine: the customer can tap and pay a sale the till shows as declined, and a fresh Pay creates a second request (a new event id = a new key). On refunds a timeout gives `refund.error.provider_declined` and LegDeclined; the cashier may then refund in cash = double refund. Fix: for a relay (and tap) payment entry, a handler kill or timeout is `outcome_unknown` (lock the tender / LegUnknown), and bound each relay call by the handler's remaining deadline (plugin side: Teya P1). | **fixed 2026-12-17** (till half): a payment handler stopped at its deadline now carries `plugins.ErrHandlerKilled`; an authorize with it is `LegUnknown` + tender lock on the first attempt (`authorizeOutcomeUnknown`), a refund with it is `refund.error.outcome_unknown` (manager-settles path kept). Tests `TestGateKillIsMarkedForPaymentEventsOnly`, `TestKilledPaymentHandlerIsOutcomeUnknown`. Plugin half: Teya P1. |
| T2 | Medium | `internal/plugins/wasm_paybroker.go:99-104` | `ErrNoDispatch` (refund op outside a bound refund dispatch: the accepted multi-leg and zero-leg cases) returns host code -2, which the plugin reads as a lost reply, so the refund becomes "outcome unknown" (LegUnknown, manager settles) although nothing was sent. Safe direction, but misleading for the accepted multi-leg refusal. Fix: for a relay provider answer `{"error":{"code":"no_dispatch"}}` so the plugin declines cleanly (or fix the plugin's -2 mapping, Teya P2). | **fixed 2026-12-17**: for a relay provider `ErrNoDispatch` is answered `{"error":{"code":"no_dispatch"}}`, not host code -2; test `TestHostFnRelayRefundWithoutDispatchIsACleanRefusal`. |
| T3 | Low | `internal/paybroker/paybroker.go` `send` (INFO per call) | Every relay call logs one INFO line (`relay teya/payment_status status=200`), about once a second during each payment. No ids or bodies (good), but log volume; `app_till_status` was already moved to Debug, relay GETs should be too. | **fixed 2026-12-17**: relay calls log at DEBUG on success (failures stay WARN); test `TestRelay_IsNotLoggedAtInfoPerCall`. |
| T4 | Low | `internal/pages/provider_connect.go` `OwnsProvider` / `relayCallAllowed` | Relay ownership is "the plugin whose payment entry key equals the provider id". Key collisions are refused at install, and plugins are signature-checked, but the till does not tie a relay provider to a first-party publisher; the cloud cannot see which plugin calls. Acceptable while relay descriptors are first-party only; revisit before third-party relay providers (ADR-0265). | deferred |
| T5 | Low (docs) | `web/help/en/card-readers.md` | Help is now provider-neutral but does not describe the pairing card (6-digit code typed on the machine, PIN to start and end). Add the steps in neutral words. | open |

Accepted items judged:
- Vendored-schema tests (channelhost/channelorder/cloudsync) failing on the stale ut-docs checkout: environmental, not blocking.
- Multi-leg relay refunds refused: fine for go-live (fails safe), but should surface as a refusal, not as unknown (T2).
- Split-tender reversal on an additional till refused: fine (main-till refund rule).
- UX nits: not blocking.
- Core gate timeout shows "declined": **not acceptable for live money with a relay terminal** (T1).

No finding on: provider neutrality in core (no Teya/SumUp name in non-test core code; the allow-lists in `devicepay`, `cardreaders`, `paybroker.Allowed` now derive from installed plugins; neutrality guard tests added), no secret on the till (relay custody pulls no token, `loadFirstToken` skips relay providers, `relayHealth` reads the cloud's state only), refund binding (refund op only inside a refund dispatch, ref pointer must equal the tender's own `transaction_ref`, ceiling = this refund's total, provider must equal the binding's), authorize binding (amount and currency from core's dispatch, never the plugin), envelope (unknown keys refused, object body, op regex, size caps), PIN gate for start/confirm/disconnect (approval only on a hop-0 `ui.action.ask`), https-only enrolment endpoint, bounded maps (`relayState` capped at `MaxProviderSlots`), logs without bodies or ids. Money stays `money.Money` until `amount.Minor()` at the binding.

## What I ran

- `go build ./...` - ok. `go vet` paybroker, plugins, pages, devicepay, cardreaders - ok.
- `go test` paybroker, devicepay, cardreaders - ok.
- `go test ./internal/plugins/ -run 'Paybroker|PayBroker|Connect|Relay|ProviderSlot|Timeout|Deadline|FirstParty|LegacyKey|LinkHosts'` - ok (the whole package exceeds the default 10 min `go test` timeout on this Mac; the full gate is reported green).
- `go test ./internal/pages/ -run 'ProviderConnect|ProviderRelay|ProviderNeutral|ProviderSource|ProviderCredential|TapFirstParty|CardReader|Refund|Tender'` - ok.
- Read the relay, custody, host-function and gate code paths end to end against the cloud relay and the Teya plugin.

## Verdict

Custody, binding and neutrality are well done. Do not take live Teya payments until T1 is fixed (with Teya P1); T2 in the same release. Split the unrelated receipt/other work off this branch before the PR.

## Deferred items

T3, T5 (cards), T4 (ADR-0265 before third-party relay providers).

Pre-flight: review record updated; help topic `card-readers.md` updated but missing the pairing steps (T5); new `en.json` keys have `en.meta.json` entries (both files in the diff); host function `payment_connect` mirrored in ut-cloud `internal/hostabi` (cloud mirror test passes against this worktree), `reference/plugin-host-functions.md` in ut-docs not verified here; `scripts/ci/cloud-mirror-files.txt` paths changed -> the PR must link the ut-cloud PR; ADR-0265/0266 still draft (accept before merge).
