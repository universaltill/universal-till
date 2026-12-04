# ut-docs#7831 — bug-report draft is per operator

## BA (orchestrator, card size XS)
Problem: the 🐞 panel draft (sessionStorage `ut-bugreport-draft`: note,
contact email since #7815, pos/open; IndexedDB blobs keyed by draft id)
survives logout and operator switch on a single-tab till. The next
manager sees the previous operator's note and address.

Acceptance:
- AC1 Manager A types a note and a contact email, logs out; manager B logs
  in and opens the panel: note empty, email shows the shop prefill.
- AC2 Same for an operator switch without a full logout (whatever the
  till's switch-user path is).
- AC3 Same operator, full page load (form POST, language change): draft
  still survives (ut-docs#2342 behaviour unchanged).
- AC4 Discarded drafts also drop their IndexedDB blobs (screenshots,
  recordings) — the existing boot-time purge of unknown draft ids does
  this once the meta is gone; verify.

## Architect
Bind the draft to the signed-in operator rather than hooking every
logout/switch path: the page exposes an opaque operator marker (no PII,
e.g. a stable per-session or per-user id already available to the
layout), `bugreport-draft.js` stores it in the meta (`owner`), and on
boot (and in `ensure`) a meta whose owner differs from the current
marker is discarded (meta removed → blobs purged as stale). No marker
(signed-out page) → also discard any existing draft. This covers logout,
switch-user, session expiry and any future path. Also clear explicitly on
the logout control if one exists client-side (belt and braces) only if
trivial. No new user-facing strings, no migration, no Go domain SQL.

## Dev notes
Branch `fix/7831-bugreport-draft-per-operator` (from main, nothing committed).

Design deviation (small): the marker is never empty. `OperatorMarker` returns
the one-way session key (`auth.SessionKey`) when signed in and the constant
`"anon"` otherwise (signed-out page, or UT_AUTH=off, which has no sessions).
"No marker -> discard" would otherwise wipe the draft on every load of an
auth-off till (breaking AC3 and the #2342 specs); with `anon` a draft owned by a
session key is still discarded the moment the page is signed out.

Files changed
- `internal/httpx/operator_marker.go` (new): `OperatorMarker(r)`.
- `internal/httpx/httpx.go`: default `operatormarker` func (baseFuncs) and the
  request-bound one in `withHelpHref`.
- `web/ui/layouts/base.html`: `<body data-ut-operator="{{ operatormarker }}">`
  (body `data-*` is already synced on boosted swaps).
- `web/public/bugreport-draft.js`: meta carries `owner`; `readMeta()` compares
  it with the body marker, and a mismatch removes the meta and deletes that
  draft's IndexedDB blobs (so `purgeStale` at panel boot and `ensure`/`set` all
  start clean). No logout hook needed (no client-side logout control hook added).
  Pre-existing owner-less drafts are dropped once.
- Tests: `internal/httpx/operator_marker_test.go`,
  `e2e/tests/bugreport-draft-7831.spec.ts` (own auth-on worker till, like
  plugin-confirm-5466; default project picks it up, no config change).
- No new strings, no CSS, no migration, no SQL. Golden HTML: see below.

AC2: the till has no separate switch-user path; switching operator is Lock
(`POST /api/auth/logout`) then the PIN pad, i.e. the AC1 flow. Idle lock and
session expiry hit the same compare.

Red -> green
- Go: `go test ./internal/httpx -run OperatorMarker` failed to build
  (`undefined: OperatorMarker`) before the implementation; passes after.
- e2e: with `bugreport-draft.js` reverted, the spec ran 1 passed (AC3), 1 failed
  (AC1/AC2 lock then manager B), 2 not run (serial). With the fix: 4/4 pass.
  AC4 asserts IndexedDB `blobs` count > 0 with a screenshot, then 0 after
  lock + other login.
- Regression: `bugreport-panel-persists-2342.spec.ts` + `bugreport-panel.spec.ts`
  + the new spec: 32 passed (default project).

Ran: gofmt (clean), `go build ./...`, `go test ./internal/httpx`, guards
guard-i18n, rtl-logical-css, no-showmodal, no-native-confirm, core-neutral,
help-topics (all ok). E2E via global playwright 1.63 with a shim
`@playwright/test` at /home/user/node_modules (outside the repo), browsers from
/opt/pw-browsers.

Golden HTML (one added line `data-ut-operator="anon"` each, nothing else):
`internal/pages/testdata/salon_golden/{menu,admin}.html` (no update flag exists;
copied from the test's saved "got" output, diff verified to be that one line) and
`internal/pages/testdata/items_demotion_off/{retail,market_stall}_items.html`
(regenerated with `UPDATE_ITEMS_DEMOTION_GOLDEN=1`). The golden tests pass:
`go test ./internal/pages -run 'Golden|Salon|ItemsDemotion|ServiceTemplate|SwitchOff'`.

Not run: the whole `./internal/pages` package (a first run hit the 10 min
`go test` timeout with goroutines parked in `enroll.kickApprovalKeyReport`; not
investigated, appears unrelated; other `internal/pages/*` subpackages passed),
golangci-lint, shellcheck, the remaining ci.yml guards, WebKit/docs-shots, help
- Help: `web/help/en/bug-reporting.md` updated at review (lock / sign-out discards the draft).

## Tester notes

- Gate: `go build ./...`, `go vet ./internal/httpx/`, `go test ./internal/httpx/` and `go test ./internal/pages -run 'Golden|Salon|ItemsDemotion|ServiceTemplate|SwitchOff'` all pass.
- e2e (default project): bugreport-draft-7831 (4) + bugreport-panel-persists-2342 + bugreport-panel = 32 passed.
- Mutation 1 (`m.owner !== operator()` made always false): AC3 passes, AC1/AC2 FAILS (panel still open, expected aria-expanded=false), the other two tests do not run (serial). Spec has teeth. Restored.
- Mutation 2 (`dropDraft` blob delete turned into a no-op): all 4 pass. AC4 does NOT pin that delete, because `purgeStale()` (boot hygiene) already removes every blob whose id is not the current draft's, and it runs once readMeta has dropped the foreign meta. So the blob cleanup is correct but double-covered. AC4 proves the end result (no blobs after the next operator signs in), not which path did it. Accepted gap; harmless.
- AC1/AC2 is not a false pass on emptiness: it first asserts the note IS present for A (before Lock), that the toggle is closed for B, and that the email equals a prefill taken from a fresh context and different from the typed address.
- Not done: no screenshots read; this change has no new visual surface (a body data attribute and JS logic). Dark/light, RTL, kiosk sizes not looked at.
- Environment: another session's e2e servers (cwd .../rev/e2e, ports 8100 etc.) were running; one run failed with EADDRINUSE and a worker-till setup 303, and passed on retry. None of those processes are mine.
- Guards: guard-i18n, guard-data-access, guard-fixed-dates, guard-rtl-logical-css all exit 0.
