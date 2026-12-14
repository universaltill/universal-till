# Review: refund leg key covers the picked line quantities (ut-docs#8141)

Date: 2026-12-13. Lane `lane:cloud-41`. Follow-up of ut-docs#7104 / #7692.

Pre-flight: no ADR (ADR-0136 D9.8 already says a changed choice mints a new key and is refused while another refund leg is open; this applies it to an equal-total line change). No migration, no `en.json` key, no help change (the refusal reuses `refund.error.other_refund_open`; no doc lists the key inputs: `docs/reference`, `web/help` grepped). No UI change, UX skipped. No cloud mirror file touched.

## What changed

- `internal/pages/refund_page.go`: the refund request id (`<attempt>:<digest>`, inside `refund:<sale>:<method>:...`) is built by a new `refundRequestID` helper whose digest adds `refund_qty_by_line` (picked quantity per original `sale_lines.id`) next to the payload and `returned_qty_by_line`. Before, only the total entered the digest, so after `outcome_unknown` for lines A a submit for lines B at the same total re-asked under A's key and the till recorded B's return lines and stock against A's provider ask. Now B gets 409 `other_refund_open` while A is open.
- `refundChoicesFromForm` runs once, before the digest; its result feeds both the key and the #7692 choices `Save` (`RequestID` set to the leg key at ask time), so the two cannot diverge. The quantities stay out of `refundPayload`, so nothing new reaches the plugin or device.
- Key stability: `json.Marshal` sorts map keys and writes floats in shortest form; quantities are trimmed and only > 0 kept (same as `refundLinesFromForm`), so `" 1 "`, `"1.0"`, `""`/`"0"` key alike. Every line always posts a `qty_N`, the prefill and the manager-approval retry (`refundQtyCanon`) resubmit the same floats.

## Upgrade window (accepted)

A refund leg left open (asked/unknown/warned) across the upgrade has an old-format key; its retry now computes a new key and gets 409 `other_refund_open` until a manager resolves the open leg. No legacy-digest shim: it would re-ask an old leg whose lines cannot be checked, bringing back the substitution this card removes. Fails closed.

## Review

Opus 5.5, independent (Sonnet built it). Verdict: approve, no blocker/should-fix. Checked retry key stability (spellings, empty/zero quantities, prefill and approval retries), that no different refund can share a key, `refundChoicesFromForm` is pure (safe to run for cash/hookless refunds), `choices.RequestID` is never empty when saved, single callers of the key builders, money stays minor units, no raw SQL outside tests.

- N1 (nit): the edited `TestRefund_OnlyAskedProviderLegsRecordChoices_7692` re-asks with the same lines (a swapped line set is now refused, which was the bug), so `qty_json` alone no longer told keep-first from overwrite, and its message was stale. **Fixed**: it also asserts the row's `rowid` is unchanged. Re-verified by the orchestrator: red with `INSERT OR IGNORE` changed to `OR REPLACE`, green restored.
- L1 (accepted): two identical original lines (one fungible pool): moving the picked unit from one to the other after `outcome_unknown` now gets 409 instead of a re-ask. Correct, since return lines are recorded per line id; a manager resolves the open leg in that rare case.
- N2 (note): `_SameLinesAnySpellingReasksSameKey_8141` and `_LinesChangeAfterSettledGoesThrough_8141` pass without the fix too (regression guards); the TDD-proving tests are the other two.

## Verification

- Dev: tests red first: `TestRefund_EqualTotalDifferentLinesWhileUnknown_Refused_8141` got 402 (B re-asked under A's open key) instead of 409; `TestRefundRequestID_QuantitiesAreInTheKey_8141` "1 vs 2 on one line must differ". Green after the fix. `gofmt`, `go build ./...`, `go vet`, full `./internal/pages/` (528 s) and `golangci-lint` on the package green.
- Tester (separate agent): PASS; two mutations (nil lines at the call site, digest ignoring lines) each turn the 8141 tests red; the 7692 prefill/resubmit tests pass.
- Reviewer re-verified the TDD claim in its own worktree (lines dropped from the digest → both tests red; restored → green).
- Orchestrator: every `ci.yml` guard runnable here passes; not runnable in this sandbox: armv7-seccomp (no qemu), shellcheck-version (no shellcheck), deadcode-baseline (fails identically on `main`: go1.27 module vs go1.26 deadcode build), cloud-mirror-link (needs PR context).
- Not checked: a driven run (no UI change; the real refund POST path is covered by the Go rig with a fake provider hook).
