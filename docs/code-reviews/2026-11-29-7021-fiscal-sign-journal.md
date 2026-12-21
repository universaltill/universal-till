# Review: fiscal sign journal, "Signed, no sale" (ut-docs#7021)

Date: 2026-11-29. Reviewer: independent (not the Dev), read-only apart from the records. Scope: `git diff origin/main...HEAD` on branch `ar-pay/integ` (HEAD 019d7401d).
Docs branch: ut-docs `ar-pay/docs7021` (contract fiscal-sign-ask 1.17.3, shipped 2026-12-21 as 1.19.1; ADR-0044 D1 amendment bullet).

## What shipped
- Migration 136 `fiscal_sign_journal` (till-local, registered in nonAdminTables), repo `FiscalSignJournalRepo`, journal written before `fiscal.sign.ask`, row deleted when the sale commits, kept as `signed_no_sale` when CompleteSale fails, `warned` by the boot pass for an asked row with no sale, `handled` by a manager (pruned after 90 days).
- Tender: a journal write failure refuses the tender with nothing asked. Refund: same unless the provider already refunded (then it asks anyway and keeps the record).
- Manager list on Settings -> Payments: GET /ui/settings/fiscal-sign-attention, POST /api/fiscal/sign-journal/handled (refund permission + fresh manager PIN, audit row, Problems item resolved). Classifier rule, en.json + en.meta.json keys, help (alerts.md, payments.md), data-model.md. No re-sign or void anywhere (ADR-0056); no legal-sufficiency wording.

## Migration
(2026-12-21: shipped as 163, renumbered past main's 162; see 2026-12-21-7021-fiscal-sign-journal-ship.md.)
136 was free on origin/main (highest 135, fetched). Checksum pinned in shipped_migrations_test.go is a691a7e7...; I recomputed it with the comment-stripping rule of `migrationChecksum` and it matches. TestShippedMigrations* passes. `CREATE TABLE IF NOT EXISTS`, CHECK on state, index; the SQL is idempotent.

## Findings
- None blocking.
- N1 (FIXED 2026-11-30: cannot-sign closes the asked row; test TestRecordFiscalSignedNoSale_CannotSignClosesAskedRow) (non-blocking, false alarm in a rare path): `recordFiscalSignedNoSale` returns early for a cannot-sign outcome without closing the asked row (fiscal_sign_journal.go, early return). In the refund path a provider-backed refund (refundDelivered) with a cannot-sign answer proceeds to CompleteSale; if that fails the row stays `asked`, and the next boot turns it into a "restart ... may have been signed" Signed, no sale entry although nothing was signed. Fix: in that early return, when Outcome is cannot-sign, call `closeFiscalSignJournal`. Rare (needs provider refund + cannot-sign + save failure); money safety unaffected (warnRefundNoReturn already lists the refund).
- N2 (non-blocking): the handled POST uses `checkStepUp` (PIN in the form), not the #7134 bound single-use approval. Same as the payment-attention precedent (#6653), so consistent; a later hardening card could move both to the bound approval.
- N3 (non-blocking, scale): the boot pass scans at most 500 asked rows per start and ListOpen is limited by attentionListMax; fine for the expected volume (rows exist only after incidents).
- N4 (docs): ADR-0044 amendment bullet has an unwrapped long line (cosmetic).
- Authz: both routes require sign-in + "refund" permission; the POST adds a manager PIN and audits (`fiscal_signed_no_sale_handled`); demo mode: POST denied, GET allowed (read-only). sale_id length bounded (200), note bounded by validLegNote.
- Repository pattern: all SQL in internal/data; data-access guard ok. Bounded: handled rows pruned at boot; asked rows are removed on every normal path (deleted on success and on cannot-sign/journal-failed paths).
- A tender retry mints a fresh SaleID (SaleInput is built per request), so the PRIMARY KEY on sale_id cannot refuse a retry.

## Verification (done by me)
- Targeted tests (SignedNoSale, CannotSign, journal repo, shipped migrations) green. guard-i18n, guard-help-topics, guard-help-breadcrumbs, guard-data-access, guard-docs-shots pass.
- Pre-flight: help alerts.md + payments.md updated; en.json + en.meta.json keys added; data-model.md updated; contract + ADR-0044 amended (no index change); docs-shots manifest fresh. No Playwright shot of the new card (hidden by default).
- Open on the card, not this review: what a merchant must do with a signed-no-sale transaction (tax adviser); Germany stays non-go-live.

## Verdict
Approve; N1 is a small follow-up.
