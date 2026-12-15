# ut-docs#7436 slice 2: every till reports its directive key

**What shipped.**
- `directive_key` moves out of the main-till-only block in `DeviceExtra`. Every till now reports it on every check-in: the main till, additional tills, satellites and kiosks.
- `set_till_plugin_setting` and `run_plugin_action` join `deviceTargetedTypes`. In this build both end as a terminal `failed` ("<type> is not supported on this till"). Nothing is decoded, opened or applied.
- There is no seal opening, decoder, migration or UI in this slice.
- **Interim exception (review H1, until ut-docs#7970):** a replica in back-office display mode reports no key and creates none.

**Decisions.** shop-config-v1 1.2.0 §4.4/§4.5 and ADR-0214 D6. No new ADR.

**Phases.**
- BA and Architect: Opus.
- Dev: Sonnet, TDD. Every new test was red first; the log is in the PR notes.
- Tester: Opus, in its own worktree.
- Independent review: Fable (security focus, because a replica now holds a key), in its own worktree. It re-ran the TDD claims with the fix reverted.

## Findings

| # | Sev | Finding | Outcome |
|---|---|---|---|
| H1 | High | A replica with `display.mode=backoffice` reports `role=backoffice`, which ut-cloud counts as a main till when choosing seal targets (`UserDirectiveTill`, `SecretTill`, `notifyMainTillKey`). Once that replica reports a key, the cloud could seal PINs, customer chunks or secrets to it, and the real main till would then fail them with `ErrKeyGone`. | **Fixed (till side).** `backofficeReplica()` suppresses the key report for that combination. New test: `cloudsync_directive_key_backoffice_test.go`, which covers a back-office replica, a back-office main till and a register-mode replica. The cloud-side fix is card ut-docs#7970. |
| M1 | Medium | `TestCloudSetPluginSecret_RefusedOnReplicaWithKey` passed even with `requirePrimaryDirective` removed (false pass). | **Fixed.** It now uses a well-formed seal to the replica's own key and asserts `not_allowed`. Removing the guard turns it red (`plugin_not_installed; want not_allowed`). |
| L1 | Low | The Tick test has no assertion that the skip is logged. | Accepted. There is no log seam, and the post counts plus the canary absence cover the behaviour. |
| L2 | Low | If a stored `failed` row's id is re-delivered after an upgrade, the till re-posts the row instead of applying it. | Accepted. The cloud does not reuse directive ids, and both types are at-most-once by contract. |
| N1–N3 | Nit | A stale comment at `cloudsync_wire.go:~654`, PIN-only wording in the unusable-key log, and the pending review record. | Fixed. |

**Checked clean by the reviewer.**
- Every key consumer is gated by `requirePrimaryDirective` before any open.
- The LAN `/api/sync/directive-key` endpoint and the LAN PIN recheck answer 409 `replica`.
- The key file goes through `paths.Data` with `MkdirAll` 0700, an atomic write and mode 0600.
- An unparseable key file is left untouched, and only the kid is logged.
- A directive addressed to another device is skipped and no result is posted.
- Old till and old cloud behave as §4.4 requires.

**Extra verification.**
- With the fix in place: `go test ./internal/pages/` (full package), cloudsync and directivekey tests, golangci-lint on the touched packages, `guard-fixed-dates`, data-access, core-neutral, i18n, mail, kiosk-engine and help-topics all pass.
- The Tester's full `go test ./... -race` run timed out in 7 packages at 600 s. Three heavy suites were running at once in the container. The one real failure, `TestAuditPage_RendersLocaleFormattedCreatedAt`, passes when run alone and does not touch this change. CI runs the authoritative gate.

**Cross-repo note.** `PluginPerTillMinTillVersion` in ut-cloud must not point at the tag that carries this slice alone. It has to wait for slices 3 and 4.

Pre-flight: help topic → n/a (no UI); `en.json` key → n/a (none); reference/contract → n/a (shop-config-v1 1.2.0 already describes this, ut-docs#7967); `docs/data-model.md` → updated; README → n/a (no stale text); mirrors → n/a (`internal/cloudsync/cloudsync.go` is on the mirror list, but no mirrored struct or field changed; `cloud-mirror:none` in the PR); follow-ups → ut-docs#7970 (cloud seal target), slices 3–8 on ut-docs#7436.

**Verdict:** ship.
