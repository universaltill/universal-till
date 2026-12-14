# Review: a write of the Stripe credential source drops the held token (ut-docs#8214 slice 1)

Date: 2026-12-14. ADR-0260 s3. Slice 1 of ut-docs#8214 (till only). The cloud writer, the registry entry, the broker source word and the help topic are slices 2–5 on the card.

Pre-flight: help topic n/a (no visible change: the till still reads the same setting, it only stops reusing a token across a source write); `en.json`/meta n/a (no keys); reference n/a; README n/a; mirrors n/a (no file in `cloud-mirror-files.txt`); ADR n/a (extends the cache-invalidation seam under ADR-0260 s3); no SQL outside `internal/data`; core-neutral: the hook is keyed by the consumer, the only Stripe name stays at the reviewed `stripe_app.go` seam. Deferred: slices 2–5 (card).

## What changed

- `internal/data/setting_write_hook.go` (new): `SetSettingWriteHook(key, fn)`, a neutral per-key hook run from `invalidateCachedSetting`. That function already runs after every settings repo write: `Set`, `SetMany`, `SetTx`, `SetIfReplica`, `Delete` and `SetFromCloud`. So the cloud `set_till_setting` and `set_setting` directives and local saves are all covered.
- `internal/data/sync_admin_repo.go`: the LAN admin bundle apply writes settings rows raw, so it runs the hook for each applied settings key after the commit.
- `internal/paybroker/credential.go`: a source generation (`credGen`, atomic). `ForgetHostCredential()` bumps it and takes no lock, so it never blocks a settings write inside a transaction. The next `HostCredential` call drops the token, the backoff and the strikes. That call also covers a re-sent `app` after a reconnect to another Stripe account.
- `internal/pages/stripe_app.go`: `wireCredentialGate` registers `paybroker.ForgetHostCredential` for `payments.stripe.credential_source`. This is the production caller that the removed test-only reset (b1718fb59) lacked.

## Review

Opus 5.5 (independent; Sonnet built it). Verdict: approve.
- Locking: `credSeenGen` is touched only under `credMu`, `credGen` is atomic, and Forget is lock-free. Every repo write path reaches the hook. The paths that skip it (GetOrCreate, promote deletes, LAN prune, restore) hold no token or restart the process.
- S1 (should-fix, fixed): a post-fetch "generation moved while in flight" branch was redundant, because the next call's top-of-call check already drops the token. No test could tell it apart (the Tester's mutant 4 also survived as an equivalent). Removed.
- N1–N3 (nits, kept): the `SetFromCloud` subtest exercises the same path as `Set` until the registry entry exists (slice 2). The re-sent-`app` test overlaps the directive subtest. The app→own test pins R5 (no `host_credential` once the source is not `app`) rather than R4.
- N4 (nit, kept): applyAdmin runs the hook on every applied settings row. This happens only on replicas, which hold no token.

## Verification

- TDD: the tests were written first and failed to compile before the implementation.
- Tester (independent Sonnet): mutants 5/6 killed. The survivor was the redundant branch, since removed (S1). A write to an unrelated key keeps the token (`TestUnrelatedSettingWrite_KeepsHeldToken`, `TestSettingWriteHook_UnrelatedKeyDoesNotFire`).
- `gofmt -l .` empty; `go build ./...`; `go vet` on data, paybroker and pages; `golangci-lint run ./...` 0 issues; `guard-core-neutral.sh` passes.
- `go test -race ./internal/data/` and `./internal/paybroker/` pass. Targeted `-race` runs of the pages Credential/StripeApp tests pass. The full `./internal/pages/` suite (over 60 min in this container) and the deadcode guard (local toolchain too old) are left to CI.
- No driven UI run: backend-only, no surface changed.
