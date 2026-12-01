# Review: delivery SDK fields, `test_only` install gate, action schema 1.1.0 (ut-docs#6988 slice T1)

- **Branch:** `feat/6988-t1-sdk-fields`, one commit `cc058a828` stacked on T0 `ab5f75d6b`. PR universal-till#2831, base `feat/6988-t0-manifest-test-only` (state at review: open, `MERGEABLE`, `CLEAN`).
- **Author:** Sonnet build (Dev agent). **Reviewer:** claude-opus-5-5, fresh context, independent of the Dev and Tester agents (Fable unavailable until 2 Dec). **Tester:** combined batch Tester (`temp/delivery-fake/tester-batch.md`, mutations T-1, T-2, T-13, T-14, T-16).
- **Card:** epic ut-docs#6988.

## What shipped

- `sdk/plugin/channel` (additive, `ContractVersion` stays 1): op kinds `order.status`, `service.set`, `menu.publish`, `availability.set`; event `order_mapped`; ask `channel.register.ask`; delivery capability names; `WebhookResult` gains `Order`, `StoreRef`, `NeverAutoAccept`, `Refused`, `ExternalOrderID` with `Validate()` (exactly one of order and refused, closed refusal codes, `store_ref` pattern); `OrderStatusPayload`; FakeHost `AskWebhook` / `QueueOrderStatus`.
- Release tills refuse a `test_only` plugin: `Manifest.RefuseOnTill` returns `ErrTestOnlyPlugin` (checked before the hosts check), so every install path, the `PersistManifest` backstop and the wasm sync refuse it; `ClassifyInstallError` maps it to the non-retryable "not compatible" message; plugin sync treats it like a cloud-hosted plugin (nothing to follow); `withoutCloudHosted` never runs one.
- The marketplace client drops `test_only` listings (`dropTestOnly`) whatever the cloud sends; both wire spellings (`testOnly`, `test_only`) are read.
- Vendored `channel-order-action-v1.json` 1.1.0 with delivery-kind wire conformance and a `DeliveryRejectReasons` drift test.

## Verification

- `go test ./...` in the `sdk/plugin` module: ok; `go vet`: clean.
- `go test ./internal/plugins -run 'TestOnly|RefuseOnTill|Persist|Manifest'`: ok (48 s). `./internal/plugins/marketplace`: ok.
- `./internal/channelactions` with `CHANNEL_ORDER_ACTION_SCHEMA=wt-d1/reference/contracts/channel-order-action-v1.json`: ok (the D1 contract is not merged yet; without the variable the drift test compares with the sibling ut-docs checkout).
- TDD: the Tester's mutations T-1 (install refusal), T-2 (listing filter), T-13/T-14 (Validate) and T-16 (reject reasons vs schema) all went red; not repeated here. My own revert-and-rerun for this batch was done on the fix-round commits (T2 branch record).

## Findings

None of blocker or important severity.

| # | Sev | Where | Finding | Outcome |
|---|---|---|---|---|
| 1 | Minor | `sdk/plugin/channel/delivery.go` `ServiceSetPayload{Open bool}` | The shape is superseded on the T2 branch (`172e230ed`: `{state, reason, until, prep_minutes}`, the shape ut-cloud sends). Between the T1 merge and the T2 merge `main` carries the old shape. | Accepted: no adapter implements `service.set` today (the Deliverect and demo plugins do not), and T2 follows. Do not cut an SDK tag or re-pin a plugin to a `main` commit between the two merges; re-pin plugins to the T2 merge. |
| 2 | Nit | `internal/pages/sync_admin.go:1333` | The log line for `ErrTestOnlyPlugin` says the plugin "runs in the cloud". | Accepted (log text only); fold into the next touch. |
| 3 | Nit | `sdk/plugin/channel/delivery.go` `CapOrderReject` comment | "the validators refuse it until ut-cloud's C0 mirror ships" goes stale once C0 merges. | Accepted. |

Pre-flight: manifest field enforcement → till (this PR) and ut-cloud listing filter (C0/C1) updated; SDK contract text → `reference/contracts/sales-channel-v1.md` section 14 (D1, ut-docs); help topic → n/a (a refused install shows the existing "not compatible" message); `en.json` → n/a; review record → this file.

Not verified: no full repo gate; the full `./internal/plugins` package was not run (over 20 minutes on this Mac).

**Verdict: APPROVED.** Merge after T0 (#2829).
