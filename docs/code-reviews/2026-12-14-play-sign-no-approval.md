# Review: play-publish sign job in environment play-sign (ADR-0194 amendment 2026-12-14)

Scope: `.github/workflows/play-publish.yml` (sign: `environment: play-sign`; header comments), `scripts/ci/play-publish-workflow_test.sh` (sign = play-sign, upload = play-internal; sign holds Azure only and cannot upload; upload holds Google only, no Azure/key; no play-production), `play-publish-workflow_mutation_test.sh` (+7 mutants), `promote-stores.sh` wording (one approval).
Order: merged only after the ut-infra apply created `play-sign` and the credential trusts it; otherwise the sign job would auto-create an unprotected environment. `PLAY_PUBLISH_ENABLED` untouched; no dispatch.
Verification: wiring test and mutation test pass; promote-stores_test passes.
Pre-flight: no UI/i18n/migration/file-write change. No secret.
Verdict: approve. Deferred: path-based review rule on play-publish.yml (card).
