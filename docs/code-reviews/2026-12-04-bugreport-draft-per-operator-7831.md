# Review — bug-report draft is per operator (ut-docs#7831)

Date: 2026-12-04 · Lane: lane:cloud-41 · Branch: `fix/7831-bugreport-draft-per-operator`
Built by: Sonnet (Dev subagent) · Reviewed by: Opus 5.5 (independent subagent, fresh context) · Tested by: Sonnet (separate Tester subagent)

## What shipped
- `internal/httpx/operator_marker.go`: `OperatorMarker(r)` = `auth.SessionKey`
  (128-bit `sha256("ut-session-key:"+token)`, server-derived from the cookie)
  or `"anon"`; bound per request in `withHelpHref`, default in `baseFuncs`.
- `web/ui/layouts/base.html`: `<body data-ut-operator="…">` (boosted swaps
  already copy body `data-*`).
- `web/public/bugreport-draft.js`: the draft meta stores `owner`; every
  `readMeta()` drops a draft (meta + its IndexedDB blobs) whose owner differs
  from the page's marker. Covers Lock, sign-out, operator switch (Lock → PIN),
  idle lock and session expiry with no per-path hook. UT_AUTH=off → always
  `"anon"`, so the #2342 survive-a-full-load behaviour is unchanged.
- `web/help/en/bug-reporting.md`: says a lock/sign-out (incl. idle lock)
  throws the draft away.
- Tests: `internal/httpx/operator_marker_test.go`, `e2e/tests/bugreport-draft-7831.spec.ts`
  (AC1/AC2 Lock → manager B sees empty note + shop-prefill email; AC3 same
  operator keeps the draft over a full load; AC4 blobs dropped); four golden
  HTML files gain `data-ut-operator="anon"` only.

## Findings
| # | Sev | Finding | Outcome |
|---|---|---|---|
| 1 | medium | Help topic still implied the draft survives the till session; manual must ship with the change (#324). | **Fixed**: `web/help/en/bug-reporting.md`. Translations are warn-only drift (ADR-0160). |
| 2 | medium | Idle lock now also discards the *same* operator's draft (new token → new marker). | **Accepted by design**: per-session is the privacy-safe binding (also protects staff sharing one login; security-first standing rule). Documented in help (finding 1). |
| 3 | low | Red run of AC1/AC2 failed at the panel `aria-expanded` check, before the note/email asserts; AC4 (serial) never independently red. | Accepted: still red for the right root cause (old draft's state restored). |
| 4 | nit | Header comment still said only "tab-scoped". | **Fixed**. |

Security checked: the marker is not the DB session hash (`hashToken` is plain
sha256), is only derived server-side, and `agentaction` uses SessionKey from
ctx only, never from a request — knowing it proves nothing. HttpOnly cookie;
html/template attribute escaping; value is hex or `anon`.

## Verification
- Reviewer: `go build ./...`, `go vet ./internal/httpx/`, `go test ./internal/httpx/`,
  golden page tests OK; Go red/green re-verified (binding stubbed →
  `TestWithHelpHref_BindsOperatorMarker` fails, restored → passes); e2e 4/4
  with fix, JS reverted → AC1/AC2 fail, AC3 passes.
- Tester: see "Tester notes" below.
- Guards run on the final tree: i18n, help-topics, help-drift, compliance-claims (+ Dev: rtl-logical-css, no-showmodal, no-native-confirm, core-neutral).

Pre-flight: help topic `updated` (bug-reporting.md); docs-shots `n/a` (no visual change); `reference/` `n/a` (no contract/behaviour doc covers the draft store); README `n/a`; en.json keys `n/a` (none added); review record `updated` (this file).

Verdict: **approve** after fixes 1 and 4.

Deferred: none.

## Tester notes (Sonnet, separate subagent) — PASS
- Go build/vet/tests and pages golden tests pass; e2e new spec (4) + persists-2342 + bugreport-panel = 32 passed.
- Mutation 1 (owner check always passes): AC1/AC2 fails — the spec has teeth. AC1/AC2 is not a false pass on emptiness (prefill captured from a fresh context and checked to differ from the typed address).
- Mutation 2 (`dropDraft` blob delete no-op): all pass, because the panel's `purgeStale()` also removes blobs of a dropped draft. AC4 pins the end state (zero blobs), not the code path. Accepted (belt and braces).
- No visual surface changed; screenshots / themes / RTL not looked at (nothing to look at).
- Guards i18n, data-access, fixed-dates, rtl-logical-css exit 0.
