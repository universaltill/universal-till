# Review: external-card audit test no longer flakes on a reader UUID containing "4242" (2026-12-09)

Card: ut-docs#7494. One test file: `internal/pages/card_external_flow_test.go`. [no-subagent: one-file test fix; dev done by the orchestrator, review by a fresh different-model agent]

## What changed
- `TestExternalTender_FormPaidStoresFieldsAndAuditsWithoutThem` checked `!strings.Contains(payload, "4242")` on the audit row. The payload also holds `reader_row_id`, a random UUID. The CI run on PR #2839 failed because that UUID was `6e4242f8-…`.
- New helper `auditCardFieldLeak` decodes `data_json` and drops only the top-level `reader_row_id`. It then walks every key and value, nested objects, arrays and numbers included. It fails when a key names a card field (`last4`, `auth_code`, `masked_pan`, `pan`, `card_number`, `cvv`, `cvc`, `track`, `bin`, `expiry`, case-insensitive), or when any key or value contains `4242` or `AB12CD`. The test still checks `"has_auth_code":true`, and it is not skipped.
- `TestAuditCardFieldLeak_IgnoresIDsContainingLast4` pins the flake deterministically with the exact payload from the failed CI run. It also has 12 leak cases: top-level and nested keys, exact and substring values, and an array holding a number.

No production code changed. The handler (`internal/pages/pos_api.go`, `external_card_tender` audit) already writes no card data.

## Findings (Sonnet, fresh context, author is Opus)
1. should-fix: the first draft checked only top-level keys and only exact values, which is weaker than the old substring check. **Fixed:** the helper now walks the whole payload recursively and uses substring matching. Only `reader_row_id` is exempt.
2. nit: the key denylist was incomplete. **Fixed:** it now also covers `card_number`, `cvv`, `cvc`, `track`, `bin` and `expiry` (CLAUDE.md card-data rule).
3. nit: there was no nested or numeric case. **Fixed:** cases added.

## Verification
- TDD: the old assertion fails on the CI payload every time, because it contains `4242`.
- Mutants:
  - Not exempting `reader_row_id` → the clean case fails ("value at reader_row_id"). Killed.
  - Exact match in place of substring (first draft) → the substring cases fail. Killed.
  - The `[]any` branch is redundant: the default `fmt.Sprint` branch still catches an array leak, so nothing is weakened.
- `go test ./internal/pages -run 'TestAuditCardFieldLeak|TestExternalTender'` passes.
- `go vet` and `golangci-lint run ./internal/pages/...` report 0 issues. `gofmt -l` is clean.
- `guard-fixed-dates.sh` passes.
- CI's `test-heavy (internal/pages)` job runs the full package with `-race`.

Verdict: accepted. Pre-flight: no i18n, migration, money or UI change; one test file plus this record.
