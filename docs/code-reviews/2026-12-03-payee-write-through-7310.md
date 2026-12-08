# Review: payee creation from an additional till writes through (ut-docs#7310)

Design and phase notes: ut-docs `docs/design/7310-payee-write-through/`
(BA, Architect, Dev, Tester, review). Docs PR: ut-docs#7833 (ADR-0063
Amendment 1, `reference/contracts/tips-suggest.md`).

## What shipped

- Main till: `POST /api/sync/users/apply` op `ensure_payee` (same bearer
  check as the users ops). Re-checks the forwarded actor against its own row
  (`authorizePayeeCreate`: active, not a payee, `worker_allocation`), creates
  or reuses the payee and writes one audit row in the same transaction
  (actor = forwarded user, payload `{via, till}`, never the name). Refusals:
  `payee_name_held`/`payee_key_held` 409, `payee_name_invalid` 400,
  `forbidden` 403, `replica` 409.
- Additional till: `payeeWriteThrough` over the shared `postUsersApply`;
  reuses a payee it holds without contacting the main till; otherwise
  forwards, validates the answer, mirrors it locally (`AuthRepo.MirrorPayee`)
  before answering. Unreachable / no bearer / older main (`invalid_op`) /
  5xx / bad answer → 409 `reports.tips.payee_main_till_unreachable`, nothing
  written on either till. Mirror failure → 500 (retry-safe).
- i18n: `reports.tips.payee_replica_use_primary` replaced by
  `reports.tips.payee_main_till_unreachable` (en + meta). Help:
  `web/help/en/reports.md`; `make docs-shots` (`en/reports.png`, manifest).

## Review

Independent review, different model from the author (Opus 5.5 reviewing
Sonnet 5.5 code), in a separate worktree. TDD re-verified by the reviewer:
forcing `authorizePayeeCreate` to true fails the two worker_allocation
tests (200, want 403); a local-`EnsurePayee` fallback on refusal fails all
five unreachable cases. Both restored and green.

| # | Severity | Finding | Outcome |
|---|---|---|---|
| M1 | medium | Main till's `ensure_payee` accepted control / bidi / zero-width names (local endpoint strips them; core `payeeNameOK` did not): a peer with a sync bearer could create a payee that looks identical to another | Fixed: `payeeNameOK` refuses invalid UTF-8, control and Cf characters, so every path does; `TestPayeeNames_RefuseControlFormatAndInvalidUTF8`, `TestSyncUsersEnsurePayee_RefusesControlAndBidiNames_7310` |
| L1 | low | `MirrorPayee` role check and upsert are separate statements; a zero-row upsert answered success | Fixed: `RowsAffected()==0` → `errPayeeReserved`; `TestMirrorPayee_ZeroRowsAffectedIsAnError` |
| L2 | low | Actor is the bearer-authed till's word | Accepted: identical to the shipped users ops (ADR-0115 §1); the main till re-checks it against its own row and audits the till |
| L3 | low | Auth-off dev mode says "no permission" on an additional till | Accepted: dev mode only |

Tester (separate agent) found the Dev's permission tests stayed green with
`user_management` swapped in (a manager holds both) and added
`TestSyncUsersEnsurePayee_GatesOnWorkerAllocationNotUserManagement_7310`,
plus refusal-writes-nothing tests on both tills and a full refusal-code
mapping test. Full gate: build, vet, gofmt, golangci-lint clean; `go test
./...` green except `internal/plugins` hitting the 10-min default timeout on
this 4-core container (passes alone in 1015 s, untouched by this diff);
210/215 build-job guards green, the rest were docs-shots (fixed since) and
shellcheck-version (no shellcheck in the container). No screenshot of the
refusal sentence (handler-level check only; 128 chars, no `max_length`).

Pre-flight: help topic updated + docs-shots regenerated; `reference/`
contract and ADR-0063 amendment updated (ut-docs#7833); `en.json` key with
`en.meta.json`; README n/a (no claim changed); ut-cloud n/a (till-to-till).

Verdict: approve.
