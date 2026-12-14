# Review — Stripe App connection on the till (ADR-0260, ut-docs#8204)

- **Branch:** `feat/stripe-app-connect-till` (from `fix/reader-pay-button-label`, PR #3043). No push, no PR yet.
- **Author:** Sonnet 5.5 (Dev). **Reviewer:** pending (a different model, per `reviewer/SKILL.md`).
- **Pre-flight:** web/help `card-readers.md` updated; docs-shots regenerated (276 passed, manifest only, Docs-Shots-Unchanged); `en.json` + `en.meta.json` updated (English only); README n/a (no claim changed); `reference/` n/a; ADR-0260 is Proposed in ut-docs (not edited here); migration 161 pinned in `shipped_migrations_test.go`; release note written by the orchestrator, deferred.

## What shipped
- `internal/paybroker/credential.go`: `credential` op (core only), token in memory, redacted in every formatter, refetch under 2 minutes left or after `invalid_host_credential`, backoff on 429/403/outage, one 5 s bounded call, main/standalone gate.
- `internal/cardreaders/list.go`: `ParseListAnswer` (<= 16 rows, known fields, label 40, only `tmr_` ids).
- Migration `161_card_reader_mode.sql`: `card_readers.mode`.
- `internal/pages/stripe_app.go`: token added (to a copy, at the last moment) to the plugin's list/state/authorize payloads when `payments.stripe.credential_source` is `app`; Find readers, test-shop auto-add, mode-mismatch refusal; decline labels.
- Settings > Payments > Card readers: Find readers, Add, empty state, "Not a reader id".

## Findings
(Reviewer fills in.)
