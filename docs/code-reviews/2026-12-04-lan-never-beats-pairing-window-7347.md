# 2026-12-04 — Desktop: "Never" beats the pairing window (ut-docs#7347)

S-3 from the ADR-0228 Fable review (row 3): on a desktop main till (the
desktop shell sets `UT_LAN_GATE=1`), **Allow other tills on this network =
Never** was bypassed — `lanAllowed` returned true on an open pairing window
before reading the mode, and **Show pairing code** opened that window, so any
device on the network got past the gate for 10 minutes.

## What shipped
- `internal/pages/lan_access.go`: the policy caches the mode with the decision
  (one settings read per TTL); `off` returns false before the window is
  checked. `lanDecideMode` avoids a second settings read.
- `internal/pages/sync_api.go`: `POST /api/sync/enroll-token` on a gated,
  non-Android till in mode `off` mints no code, opens no window and answers
  200 (htmx swaps only 2xx, ut-docs#1499) with a localized alert.
- `internal/lanaccess.Gated()` (`UT_LAN_GATE=1`), also used by `server.go`.
- `sync.error.lan_access_never` (en.json + en.meta.json); `web/help/en/multitill.md` step 1.

## Review
Dev: Sonnet subagent (TDD). Tester + Reviewer: fresh Opus 5.5 subagent.

| # | Finding | Severity | Resolution |
|---|---|---|---|
| F1 | Refusal applied on every non-Android till, but the gate exists only under `UT_LAN_GATE=1`; a Pi with a stored Never would refuse codes it can't enforce, contradicting the help | Low | Fixed: guard on `lanaccess.Gated()`; `TestEnrollToken_NeverWithoutGateStillMintsCode` |
| F2 | `lanMode` reads a settings error as `auto` (fails open) | Low, pre-existing | Accepted: existing behaviour from ut-docs#6955, unchanged by this card; a DB that can't read settings can't do much else either |
| F3 | Two settings reads per refresh | Nit | Fixed (`lanDecideMode`) |
| F4 | Message didn't say where the setting is | Nit | Fixed: "In Settings → Tills & devices, …" |

## Verification
- TDD re-verified by the reviewer in a worktree: with the Go fix reverted,
  `TestLANPolicy_NeverBeatsPairingWindow` and
  `TestEnrollToken_NeverMintsNoCodeAndOpensNoWindow` fail with the claimed
  errors; restored, they pass. Both also assert auto still opens.
- `go test ./internal/pages/ -run 'Sync|Enrol|LAN|Pair|ShortCode|Tills|TLS'`,
  `./internal/lanaccess/`, `./internal/server/` ok; new tests `-race -count=5` ok.
  The full `internal/pages` `-race` run hit the 10-min timeout and an
  unrelated pre-existing race (`audit_page_test.go` vs `WasmRuntime.Sync`);
  CI is the gate for the full package.
- Guards: i18n, i18n-meta, help-topics, fixed-dates, data-access,
  core-neutral, rtl-logical-css, no-native-confirm: pass.

Pre-flight: help topic updated (multitill.md step 1; no screenshot shows the
refusal, docs-shots n/a); en.meta.json updated; reference/ n/a (no page
describes the desktop gate); README n/a; ADR n/a (code now matches
ADR-0228 review row 3 and the documented meaning of Never).

Verdict: approve.
