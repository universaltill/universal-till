# Review: back-office replica reports its directive key (ut-docs#7970 slice 2)

Date: 2026-12-07 · Lane: `lane:cloud-41` (routine `:41`) · Branch `7970-s2-backoffice-replica-key`

## What shipped
- `internal/pages/cloudsync_wire.go`: the interim `backofficeReplica()` (ut-docs#7436 slice 2,
  review H1) is replaced by `unrecognisedBackofficeReplica()`. A replica in back-office mode now
  reports (and creates) its `directive_key` once it holds a valid `sync.till_role`. Its check-in
  then sends `till_role`, and ut-cloud excludes it from main-till seal targets
  (`claims.SealExcluded` rule (b), ut-cloud#1353, live). A back-office replica with no valid
  `sync.till_role` (joined an older main till, before its first admin pull) still reports none.
- Test `TestDeviceExtra_DirectiveKey_BackofficeReplica` (replaces `…BackofficeReplicaOmitted`):
  covers an empty or invalid role (no key, no key file), `additional` (key reported, file
  created), and register mode (reported, same key, no rotation).
- `docs/data-model.md` updated. ut-docs `reference/till-user-directives.md` §1/§1a updated in the
  paired ut-docs PR.

## Review (independent, Sonnet; author Opus)
- **M1, fixed:** the first version reported the key from every back-office replica. If a replica
  sends no `till_role` and holds an `unrecorded` or legacy credential, cloud rules (b) and (c)
  both miss it, so the cloud could seal PINs or secrets to a till that never opens them, and the
  directive would stall. Fixed by the narrower guard above.
- **M2, fixed:** wording said "ut-cloud never picks a replica-joined device". The comment, test
  header and data-model now name the rule and its condition.
- **M3, fixed:** no test for the no-role case. It is now in the test.
- **Low, noted:** H1 of `2026-12-07-7436-s2-any-till-directive-key.md` is lifted by this record.
- **Safety net, verified by the reviewer:** a replica skips main-till-only types in Tick
  (`cloudsync.go` ~773) and `requirePrimaryDirective` refuses them. The worst case is therefore a
  stalled directive, never an opened seal.

## Tester (separate Sonnet agent) and orchestrator re-verification
- `-race` on `DirectiveKey|TestCloudUserDirective_Replica|CloudRoleDirective_Satellite`: pass.
  `cloudsync` with `-race`: pass. The full `pages` package hit the local 600 s `-race` timeout, so
  CI runs it. `go vet`, `gofmt`, `golangci-lint` (pages): clean.
- Mutation in both directions: forcing the guard to always hide the key turns the test red
  (`till_role additional reports no directive_key`). Forcing it to never hide the key turns it red
  (`till_role "": … reported a directive_key`). With the guard restored, it is green.

Pre-flight: help topic → n/a (no UI); `en.json` → n/a; reference → updated (ut-docs
`reference/till-user-directives.md`, paired PR); `docs/data-model.md` → updated; README → n/a;
mirrors → n/a (`cloudsync_wire.go` is not on `cloud-mirror-files.txt`; cloud already live);
follow-ups → none new (the remaining §1a known gaps are tracked on ut-docs#7549 and epic #6967).

Verdict: approve after fixes (all applied).
