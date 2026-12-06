# Review — remove `GET /ui/tills/roster` and `tills-live.js` (ut-docs#7322)

- **Date:** 2026-12-06
- **Branch:** `chore/7322-remove-tills-roster-route`
- **Card:** universaltill/ut-docs#7322 (follow-up of universal-till#2814, part of ut-docs#7304, epic ut-docs#7097)
- **BA / Architect:** scoped by the orchestrator from code reading (easy card, no fan-out)
- **Built by:** Sonnet (Dev)
- **Reviewed + tested by:** Opus 5.5 (Tester + Reviewer). The reviewer model differs from the author's.

Pre-flight: help topic n/a (no visible change: the route and the script had no caller; `web/help/` never named either); docs-shots surface hash refreshed with `update-docs-shots-surface-hash.sh`, pixel-neutral (dead route, dead script, comments, an unread `data-live-cell` attribute) — commit needs the `Docs-Shots-Unchanged: true` trailer; `en.json` n/a (no strings); README n/a (never named the route); reference docs n/a (no `docs/` page names the route or the script); follow-ups none.

## What shipped

- `GET /ui/tills/roster` is gone: `registerTillsRoster` removed from `internal/pages/tills_roster.go` and from `init.go`; its demo-mode deny-list entry removed (`GET /ui/tills/section/{id}`, which serves the roster now, stays denied). `tillsRosterData` stays (the Other tills section renders it).
- `web/public/tills-live.js` deleted and its `<script>` dropped from `settings.html`. The `data-live-cell` markers in `tills_roster.html`, which only that script read, are removed too (review fix).
- Every Go test that used the roster route now goes through the real section route `GET /ui/tills/section/others` (`registerTillsTabs`): `cloud_link_test.go`, `tills_discovery_id_test.go`, `till_update_now_test.go`, `link_status_test.go`, `till_role_test.go`, `till_rotate_tls_key_test.go`, `tills_one_list_7097_test.go`.
- New `tills_roster_removed_7322_test.go` pins the removal: no registered route pattern names `/ui/tills/roster`, the route 404s, `tills-live.js` is gone and unreferenced, no `data-live-cell` is left.
- e2e `tills-roster-pairing-7097.spec.ts`: the "status cells kept" test exercised only the removed merge. It now refreshes the roster as the row buttons do (`UT.refreshRegion('#tills-roster')` → `/ui/tills/section/others`) and asserts the row is re-rendered once, with one `#tills-roster` (no nesting, no duplicate row).
- Comments in `httpx.go`, `tills_roster.go`, `tills_roster.html` and `settings.html` now describe the one tree poll (ut-docs#7304).

**Architect question (does refresh-region go through `htmx:beforeSwap`?)** — No. `refresh-region:<id>` (`inline-actions.js`) calls `UT.refreshRegion` (`web/public/app.js` ~4643), which does `fetch(data-ut-refresh-url)`, `DOMParser`, `live.replaceWith(fresh)`, `htmx.process(fresh)`: no htmx swap, so `tills-live.js` never intercepted a row-button refresh. Its only remaining trigger was an htmx request targeting `#tills-roster`, i.e. the old poll that #7304 replaced (tills-tree.js targets `tills-others-body` / `tills-old-body`). The script was fully dead. Verified by reading the code.

## Findings

| # | Sev | Finding | Outcome |
|---|---|---|---|
| 1 | Medium | The rewritten e2e could pass falsely: `UT.refreshRegion` falls back to a **full page reload** on a non-2xx or a missing region, and a reload also re-renders the row (`__kept` gone), so a broken section route would still turn the test green. | **Fixed.** The test now requires `UT.refreshRegion(...)` to resolve `true` (the in-place swap) before checking the row. |
| 2 | Low | `data-live-cell` on three roster cells was the removed script's hook; nothing reads it any more, and it suggests a cell-only merge that no longer exists. | **Fixed.** Removed; `TestTillsLiveJS_IsGone` now fails if it comes back (verified: fails against the old partial, passes after). |
| 3 | Nit | `settings.html` comment above the tills-tree script still said "ut-docs#7097: the roster's live cells". | **Fixed** (now names the one #7304 poll). |
| 4 | Nit | The 404 half of `TestTillsRosterRoute_IsNoLongerRegistered` uses `tillsTabsMux`, which never registered the roster route, so it passes either way. The AST scan of registered patterns is the real guard (it failed against the restored route). | **Accepted.** Harmless; documents the expected status. |
| 5 | Nit | Three template tests (`cloud_link`, `tills_discovery_id`, `till_update_now`) render the partial directly; the request URL they now name is cosmetic. | **Accepted.** No coverage change; the handler-level tests do go through the section route. |

Moved tests: no assertion was weakened or deleted. The handler tests now go through `tillsPageData` + the section fragment, which also applies the ut-docs#7097 old-entries filter (`tills_tabs.go`), the same rule the removed handler re-applied, and the same `sync_management` gate (the cashier check in `TestTillsRoster_ShowsEachPeerLive` still runs). The one e2e assertion that was inverted (row kept → row re-rendered) tested only the removed merge.

Reference sweep (whole tree incl. `web/help`, `docs`, `scripts`, `e2e`, embed/asset lists, CSP, service worker): the only remaining `tills/roster` text is the negative assertion in `tills_poll_7304_test.go` (still valid) and the new 7322 test; `tills-live` appears only as the unrelated `data-tills-live` status line and in the new test. Assets are served from the embedded `web/public` tree with `assetv` per tag, so no separate manifest named the file.

## Verification

- **TDD re-verified** inline: restored `tills-live.js`, `init.go`, `settings.html`, `tills_roster.go` from `origin/main`; `go test ./internal/pages/ -run 'TestTillsRosterRoute_IsNoLongerRegistered|TestTillsLiveJS_IsGone'` failed for the right reasons ("route GET /ui/tills/roster is registered", "tills-live.js still exists", "settings.html still references tills-live.js"); restored HEAD, both pass. (`-run 7322` matches no test name; the tests were selected by name.) The added `data-live-cell` assertion was checked the same way.
- `gofmt -l .` clean, `go build ./...`, `go vet ./internal/pages/...`, `golangci-lint run ./internal/pages/...` (0 issues).
- `go test ./internal/pages/... ./internal/httpx/... -count=1`: all ok (pages 570 s), run after the review fixes; includes `TestDemoRouteClassification`.
- Guards pass: `guard-docs-shots.sh` (after the surface refresh), `guard-help-topics.sh`, `guard-i18n.sh`, `guard-demo-env.sh`, `guard-no-inline-handlers.sh`, `guard-fixed-dates.sh`, `guard-data-access.sh`.
- `guard-deadcode-baseline.sh` not runnable locally: the pinned deadcode tool rejects the go1.27 module. Manual check: `withoutOldEntries`, `asTills`, `oldEntriesFrom`, `tillsOthersView` keep non-test callers (`tills_tabs.go`); baseline untouched. CI runs the guard.
- e2e not run: the worktree has no `e2e/node_modules`, no `@playwright/test` or browser cache, and the suite needs the server build plus its fake servers. The spec change was checked by reading it against `tills_section_others.html` (`#tills-roster` carries `data-ut-refresh="#tills-roster"` and `data-ut-refresh-url="/ui/tills/section/others"`, so the host is the element itself and the swap replaces it, not its contents). CI runs it.
- Visual surface: not looked at; nothing visible changed (removing an unread attribute and a dead script).

## Verdict

Approve, with the three review fixes above (e2e false-pass guard, dead `data-live-cell` hooks, stale comment).
