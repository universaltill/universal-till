# Review: pin the Play upload certificate (ut-docs#6410)

Shipped: `android/app/play-upload-cert-sha256.txt` now holds the SHA-256 of the upload certificate (public fingerprint, not a secret), comments kept.
Digest: from `openssl x509 -fingerprint -sha256` on the upload cert, lowercase, no colons; starts bac78229, ends 1550 as pinned by the ut-infra checker. Not equal to the release cert in `apk-signer-sha256.txt`.

Findings: none. The workflow regex `^[0-9a-f]{64}$` matches. No secret, no workflow change, `PLAY_PUBLISH_ENABLED` untouched.
Verification: check-play-pins.sh passes; check-play-pins_test, set-play-upload-pin_test, play-publish-workflow_test, play-publish-workflow_mutation_test all pass.
Pre-flight: no code, UI, i18n, migration or file-write paths touched.
Verdict: approve. Deferred: none.
