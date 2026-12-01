# Review: vendored channel-order contracts refreshed to 1.1.0 (ut-docs#7632)

Branch `fix/7632-vendored-channel-order`. Reviewer: Opus 5.5 (Dev was Sonnet; Fable unavailable). Combined Tester + Reviewer batch ("PR doctor" batch 2).

## What shipped
- `internal/cloudsync/testdata/channel-order-v1.json` and `internal/channelactions/testdata/channel-order-action-v1.json` replaced by the ut-docs `origin/main` copies (contract 1.1.0, ut-docs#7410). Byte-equal (`cmp`) to `git show origin/main:reference/contracts/...` at ut-docs d1af054a.
- `internal/cloudsync/channel_order_directive_test.go`: `undeclaredTopLevelKeys` (`redacted`) and `undeclaredDeliveryKeys` (`expired_by_platform`, `writeback`) allow-lists used by the two schema-to-decoder drift tests, and `TestChannelOrderDecoderRefusesUndeclaredContractKeys`, which pins that the decoder still refuses those keys and that every allow-listed key exists in the schema (a stale entry fails).
- Decoder unchanged: the till keeps refusing the three keys.

## Is refusing the keys right?
Yes. ADR-0215 amendment 2026-11-30 item 9: "`redacted` is sent only to tills that declare the version supporting it (the till refuses unknown fields); older tills keep receiving terminal + empty note". The contract descriptions of `delivery.expired_by_platform` and `delivery.writeback` say the same ("Sent only to tills that declare support (older tills refuse unknown keys inside `delivery`)"). The till declares no support yet, so its strict decoder must keep refusing them; accepting them silently would claim a capability (Sending state, ticket on `confirmed`, redacted note handling) the till does not implement. ut-cloud `origin/main` does not emit any of the three keys in the till directive today (grep: only the my. inbox `Writeback` structs, a different payload), and its embedded contract copy predates 1.1.0.

## Findings
| # | Sev | Finding | Status |
|---|---|---|---|
| R1 | Nit | Tester: delivery allow-list entries were never checked to exist in the schema. | Fixed (existence check added; Tester proved it with a bogus entry). |
| R2 | Nit | Tester: var block split the `MatchesContractSchema` doc comment from its func. | Fixed. |
| R3 | Info, cross-repo | The cloud-side "send only to declaring tills" gate is not built yet; it must exist before ut-cloud emits these keys, or every till refuses those orders. ut-cloud's embedded `internal/channelorder/contract/channel-order-v1.json` also needs the 1.1.0 refresh (its sibling-checkout mirror test will fail locally once this merges). | Deferred to the ut-docs#7410 build cards (cloud side), not this card. |
| R4 | Info | CI checks only the order schema for drift; the action-schema drift test runs locally only. | Accepted (pre-existing). |

## Verification (re-run by the Reviewer)
- `CHANNEL_ORDER_SCHEMA=<ut-docs main copy> CHANNEL_ORDER_ACTION_SCHEMA=<ut-docs main copy> go test -count=1 ./internal/cloudsync/... ./internal/channelactions/...`: ok, ok. `-v` on `VendoredSchemaIsCurrent|RefusesUndeclared|MatchesContractSchema`: all PASS.
- Revert-run-restore: test file reverted to HEAD with the new schemas -> `TestChannelOrderDecoderMatchesContractSchema` FAIL ("schema field \"redacted\" is refused by the decoder"), `_NestedObjects` FAIL (`writeback`, `expired_by_platform`); restored -> PASS.
- `gofmt -l` clean, `go vet ./internal/cloudsync/` clean.

Pre-flight: test and testdata only; no product code, no secret, no file write, no path, no UI, no locale, no help topic touched; ADR-0215 amendment item 9 followed.

## Verdict
APPROVE.
