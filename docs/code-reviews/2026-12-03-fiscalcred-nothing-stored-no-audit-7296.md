# Review: fiscal_credential_get answers -1 first when nothing is stored (ut-docs#7296)

Follow-up to the WP2 review (`2026-12-03-fiscal-cloud-credential-connect-7296.md`). Germany shadow/test only; no compliance claim.

Finding (Opus 5.5, WP3 plugin review, M-1): the German signer plugin asks for the credential once per `fiscal.sign.ask`. On every till not using a cloud provider the provider reads as none/unset (or the till is a satellite), so the host answered -2 and wrote a `permission_denied` audit row per sale, an extra DB write inside the 3000 ms signing budget.

Fix: the host loads the stored record right after the permission and active-owner checks; nothing stored returns -1 with no audit row. The satellite, provider and record-provider gates still refuse (and audit) when a record exists, so no credential is ever released that was refused before. Test `TestFiscalCredential_NothingStoredWritesNoAuditRowWhateverTheRoleOrProvider` (satellite, none, hardware) fails on the old order ("code -2, want -1", verified by reverting the fix) and passes now; the existing refusal and audit tests pass unchanged.

Reference doc note: `-1` nothing stored is now evaluated before the role and provider gates (no audit row); follow-up in ut-docs.

Pre-flight: reference page `deferred -> docs PR with the batch follow-ups`; en.json `n/a`; help `n/a` (no UI).

Verdict: approved (Opus found it; Sonnet fixed; targeted tests pass; full gate runs in CI).
